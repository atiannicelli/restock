package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/catalog"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

// servedOf captures what an entry serves now, with its inventory entry when its volume is mounted.
func (p *Pipeline) servedOf(e *model.StockEntry) served {
	s := served{VolumeID: e.VolumeID, Path: e.Internal.Path, Files: append([]string(nil), e.Internal.Files...),
		Meta: copyMeta(e.Internal.Meta), Version: e.Version, Bytes: e.Bytes, CatalogVersion: e.Internal.CatalogVersion,
		ContentHash: e.Internal.ContentHash, Variant: e.Variant, Params: e.Params, Title: e.Title}
	if root, ok := p.cfg.Volumes.Root(e.VolumeID); ok && e.Version != nil {
		if m, err := volumes.ReadInventory(root); err == nil {
			if me, ok := m.Entries[e.ID]; ok {
				s.Inventory = &me
			}
		}
	}
	return s
}

func copyMeta(m map[string]string) map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// applyServed sets the entry's active-version fields from s.
func applyServed(e *model.StockEntry, s served) {
	e.VolumeID, e.Version, e.Bytes, e.Variant, e.Params, e.Title = s.VolumeID, s.Version, s.Bytes, s.Variant, s.Params, s.Title
	e.Internal.Path, e.Internal.Files, e.Internal.Meta = s.Path, s.Files, copyMeta(s.Meta)
	e.Internal.CatalogVersion, e.Internal.ContentHash = s.CatalogVersion, s.ContentHash
}

// servedFor is what a service sees for s.
func (p *Pipeline) servedFor(e *model.StockEntry, it *catalog.Item, s served) core.Served {
	c := *e
	applyServed(&c, s)
	out := core.Served{Entry: &c, Item: it, Files: s.Files}
	if s.Path != "" {
		if root, ok := p.cfg.Volumes.Root(s.VolumeID); ok {
			out.Dir = filepath.Join(root, s.Path)
		}
	}
	return out
}

// healthTimeout is the configured health-check bound, or longer for a service that asks for it.
func (p *Pipeline) healthTimeout(svc core.Service) time.Duration {
	if s, ok := svc.(core.SlowHealth); ok && s.HealthTimeout() > p.cfg.HealthTimeout {
		return s.HealthTimeout()
	}
	return p.cfg.HealthTimeout
}

func sameLocation(a, b served) bool { return a.VolumeID == b.VolumeID && a.Path == b.Path }

// swapIn runs activate, health and cleanup. Activation is not interrupted by a cancel; a cancel that arrives during
// it rolls the swap back once activation finishes. Any failure leaves the previous version live.
func (p *Pipeline) swapIn(h *handle, it *catalog.Item, a core.Adapter, env *core.Env, req core.Request, staged string, next func(prev served) served) error {
	actx := context.WithoutCancel(h.ctx)
	svc := p.cfg.Services.For(it)
	defer func() {
		p.mu.Lock()
		h.activating = false
		p.mu.Unlock()
	}()
	err := p.phase(h, model.PhaseActivate, gateLocal, func() error {
		p.mu.Lock()
		h.activating = true
		p.mu.Unlock()
		sw := p.state(h).Swap
		if sw == nil {
			e, err := p.getEntry(actx, h.doc.StockID)
			if err != nil {
				return err
			}
			prev := p.servedOf(e)
			sw = &swap{Prev: prev, Next: next(prev), Staged: staged}
			p.setState(h, func(s *jobState) { s.Swap = sw })
		}
		if err := p.activate(actx, h, it, svc, sw); err != nil {
			p.logf(h.doc.ID, "error", "Activation failed: %v", err)
			p.rollback(actx, h, it, a, env, req, svc, sw)
			return err
		}
		p.setState(h, func(s *jobState) { s.Changed = true })
		return nil
	})
	if err != nil {
		return err
	}
	sw := p.state(h).Swap
	if sw == nil {
		return problem.Internal("activation record missing")
	}
	err = p.phase(h, model.PhaseHealth, gateNone, func() error {
		if svc == nil {
			p.setPhase(h, model.PhaseHealth, "skipped")
			return nil
		}
		e, err := p.getEntry(actx, h.doc.StockID)
		if err != nil {
			return err
		}
		hctx, cancel := context.WithTimeout(actx, p.healthTimeout(svc))
		defer cancel()
		if err := svc.Health(hctx, p.servedFor(e, it, sw.Next)); err != nil {
			p.logf(h.doc.ID, "error", "Health check failed: %v", err)
			p.rollback(actx, h, it, a, env, req, svc, sw)
			return problem.Internal("The new version failed its health check, so the previous one is still served: " + err.Error())
		}
		p.logf(h.doc.ID, "info", "Health check passed.")
		return nil
	})
	if err != nil {
		return err
	}
	p.mu.Lock()
	cancelled := h.cancelReq
	p.mu.Unlock()
	if cancelled {
		p.rollback(actx, h, it, a, env, req, svc, sw)
		return errCancelled
	}
	return p.phase(h, model.PhaseCleanup, gateNone, func() error {
		p.retire(actx, h, it, a, env, sw)
		return nil
	})
}

// activate moves the new version into place, records it on the entry and the volume inventory, then has the service
// serve it. Every step is idempotent so a resumed job can repeat it.
func (p *Pipeline) activate(ctx context.Context, h *handle, it *catalog.Item, svc core.Service, sw *swap) error {
	root, ok := p.cfg.Volumes.Root(sw.Next.VolumeID)
	if !ok {
		return problem.Conflict("volume_offline", "The volume went offline during activation.")
	}
	if sw.Staged != "" && sw.Next.Path != "" {
		if err := moveInto(sw.Staged, filepath.Join(root, sw.Next.Path)); err != nil {
			return err
		}
	}
	e, err := p.UpdateEntry(ctx, h.doc.StockID, func(x *model.StockEntry) error {
		applyServed(x, sw.Next)
		x.Internal.PreviousPath = sw.Prev.Path
		return nil
	})
	if err != nil {
		return err
	}
	if sw.Next.Inventory != nil {
		if err := volumes.UpdateInventory(root, func(m *volumes.Inventory) error {
			m.Entries[h.doc.StockID] = *sw.Next.Inventory
			return nil
		}); err != nil {
			return err
		}
	}
	p.logf(h.doc.ID, "info", "Activated version %s.", deref(sw.Next.Version))
	p.servMu.Lock()
	defer p.servMu.Unlock()
	srv := p.servedFor(e, it, sw.Next)
	if svc != nil {
		if err := svc.Activate(ctx, srv); err != nil {
			return err
		}
	}
	p.active[h.doc.StockID] = srv.Dir
	return nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// rollback puts the previous version back: the entry, the service, the inventory, then deletes the new files.
func (p *Pipeline) rollback(ctx context.Context, h *handle, it *catalog.Item, a core.Adapter, env *core.Env, req core.Request, svc core.Service, sw *swap) {
	p.logf(h.doc.ID, "warn", "Rolling back to the previous version.")
	id := h.doc.StockID
	e, err := p.UpdateEntry(ctx, id, func(x *model.StockEntry) error {
		applyServed(x, sw.Prev)
		x.Internal.PreviousPath = ""
		return nil
	})
	if err != nil {
		p.logf(h.doc.ID, "error", "Rollback: restoring the entry failed: %v", err)
	}
	if e != nil {
		p.servMu.Lock()
		err = nil
		if sw.Prev.Version != nil {
			srv := p.servedFor(e, it, sw.Prev)
			if svc != nil {
				err = svc.Activate(ctx, srv)
			}
			if err == nil {
				p.active[id] = srv.Dir
			} else {
				// Not served: the next Reconcile tries again.
				delete(p.active, id)
			}
		} else {
			if svc != nil {
				err = svc.Deactivate(ctx, p.servedFor(e, it, sw.Next))
			}
			delete(p.active, id)
		}
		p.servMu.Unlock()
		if err != nil {
			p.logf(h.doc.ID, "error", "Rollback: the service didn't take the previous version back: %v", err)
		}
	}
	if root, ok := p.cfg.Volumes.Root(sw.Next.VolumeID); ok {
		err := volumes.UpdateInventory(root, func(m *volumes.Inventory) error {
			if sw.Prev.VolumeID == sw.Next.VolumeID && sw.Prev.Inventory != nil {
				m.Entries[id] = *sw.Prev.Inventory
			} else {
				delete(m.Entries, id)
			}
			return nil
		})
		if err != nil {
			p.logf(h.doc.ID, "error", "Rollback: inventory: %v", err)
		}
		if sw.Next.Path != "" && !sameLocation(sw.Prev, sw.Next) {
			if err := os.RemoveAll(filepath.Join(root, sw.Next.Path)); err != nil {
				p.logf(h.doc.ID, "error", "Rollback: deleting the new version: %v", err)
			}
		}
	}
	if ext, ok := a.(core.ExternalStore); ok && sw.Prev.Version == nil && sw.Next.Version != nil {
		if err := ext.RemoveVersion(ctx, env, req, *sw.Next.Version); err != nil {
			p.logf(h.doc.ID, "warn", "Rollback: removing the new version: %v", err)
		}
	}
	p.setState(h, func(s *jobState) { s.Swap, s.Changed = nil, false })
}

// retire deletes the previous version once the new one is healthy.
func (p *Pipeline) retire(ctx context.Context, h *handle, it *catalog.Item, a core.Adapter, env *core.Env, sw *swap) {
	id := h.doc.StockID
	if ext, ok := a.(core.ExternalStore); ok {
		if sw.Prev.Version != nil && (deref(sw.Prev.Version) != deref(sw.Next.Version) || sw.Prev.Variant != sw.Next.Variant) {
			if req, err := p.request(it, sw.Prev.Variant, sw.Prev.Params); err == nil {
				if err := ext.RemoveVersion(ctx, env, req, *sw.Prev.Version); err != nil {
					p.logf(h.doc.ID, "warn", "Couldn't remove the previous version: %v", err)
				}
			}
		}
	} else if sw.Prev.Path != "" && !sameLocation(sw.Prev, sw.Next) {
		if root, ok := p.cfg.Volumes.Root(sw.Prev.VolumeID); ok {
			dir := filepath.Join(root, sw.Prev.Path)
			if err := os.RemoveAll(dir); err != nil {
				p.logf(h.doc.ID, "warn", "Couldn't delete the previous version: %v", err)
			} else {
				p.logf(h.doc.ID, "info", "Deleted the previous version.")
			}
			if sw.Prev.VolumeID != sw.Next.VolumeID {
				_ = volumes.UpdateInventory(root, func(m *volumes.Inventory) error {
					delete(m.Entries, id)
					return nil
				})
				if parent := filepath.Dir(dir); filepath.Base(parent) == id {
					_ = os.Remove(parent)
				}
			}
		} else {
			p.logf(h.doc.ID, "warn", "The previous version's volume is offline; its files were not deleted.")
		}
	}
	_, _ = p.UpdateEntry(ctx, id, func(x *model.StockEntry) error {
		if x.Internal.PreviousPath == "" {
			return errUnchanged
		}
		x.Internal.PreviousPath = ""
		return nil
	})
}
