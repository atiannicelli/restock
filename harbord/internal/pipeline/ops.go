package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/atiannicelli/snug-harbor/harbord/internal/alerts"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/events"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/preflight"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
	"github.com/atiannicelli/snug-harbor/harbord/internal/store"
	"github.com/atiannicelli/snug-harbor/harbord/internal/volumes"
)

func (p *Pipeline) setResult(h *handle, msg string) {
	p.mu.Lock()
	h.doc.ResultMessage = &msg
	p.mu.Unlock()
}

// recordedFiles returns the active version's files as recorded in the volume inventory, or by name only.
func (p *Pipeline) recordedFiles(root string, e *model.StockEntry) []volumes.InventoryFile {
	if m, err := volumes.ReadInventory(root); err == nil {
		if me, ok := m.Entries[e.ID]; ok && me.Path == e.Internal.Path && len(me.Files) > 0 {
			return me.Files
		}
	}
	out := make([]volumes.InventoryFile, 0, len(e.Internal.Files))
	for _, f := range e.Internal.Files {
		out = append(out, volumes.InventoryFile{Name: f, Bytes: -1})
	}
	return out
}

// runVerify re-checks the active version's files against their recorded sizes and SHA-256 digests (or, for models,
// runs the service's health check). It downloads nothing.
func (p *Pipeline) runVerify(h *handle) error {
	ctx := h.ctx
	e, err := p.getEntry(ctx, h.doc.StockID)
	if err != nil {
		return err
	}
	if e.Version == nil {
		return skip{"Nothing to verify yet."}
	}
	it, _ := p.anyItem(e.ItemID)
	return p.phase(h, model.PhaseVerify, gateLocal, func() error {
		if e.Internal.Path == "" {
			svc := p.cfg.Services.For(it)
			if svc == nil {
				p.setResult(h, "Nothing to verify for this item.")
				return nil
			}
			hctx, cancel := context.WithTimeout(ctx, p.healthTimeout(svc))
			defer cancel()
			if err := svc.Health(hctx, p.servedFor(e, it, p.servedOf(e))); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return problem.Internal("The health check failed: " + err.Error())
			}
			p.setResult(h, "The health check passed.")
			return nil
		}
		root, ok := p.cfg.Volumes.Root(e.VolumeID)
		if !ok {
			return problem.Conflict("volume_offline", "The volume holding this entry is not mounted.")
		}
		dir := filepath.Join(root, e.Internal.Path)
		files := p.recordedFiles(root, e)
		var total, done int64
		for _, f := range files {
			if f.Bytes > 0 {
				total += f.Bytes
			}
		}
		prog := p.progress(h, model.PhaseVerify)
		for _, f := range files {
			path := filepath.Join(dir, filepath.FromSlash(f.Name))
			info, err := os.Stat(path)
			if err != nil {
				return problem.Internal(fmt.Sprintf("%s is missing from the active version.", f.Name))
			}
			if f.Bytes >= 0 && info.Size() != f.Bytes {
				return problem.Internal(fmt.Sprintf("%s is %d bytes; %d were recorded.", f.Name, info.Size(), f.Bytes))
			}
			if f.SHA256 != "" {
				base := done
				sum, err := hashFile(ctx, path, func(n int64) { prog(base+n, total, "Checking "+f.Name) })
				if err != nil {
					return err
				}
				if sum != f.SHA256 {
					return problem.Internal(fmt.Sprintf("%s doesn't match its recorded checksum.", f.Name))
				}
			}
			done += info.Size()
		}
		p.setResult(h, fmt.Sprintf("All %d files verified.", len(files)))
		return nil
	})
}

// runMove copies the active version to another volume, then swaps it in like a restock and deletes the old copy.
func (p *Pipeline) runMove(h *handle) error {
	ctx := h.ctx
	st := p.state(h)
	e, err := p.getEntry(ctx, h.doc.StockID)
	if err != nil {
		return err
	}
	it := p.item(e.ItemID)
	if it == nil {
		return problem.New(422, "item_not_available", "The catalog no longer has this item.")
	}
	if e.Version == nil {
		if _, err := p.UpdateEntry(ctx, e.ID, func(x *model.StockEntry) error {
			x.VolumeID = st.VolumeID
			return nil
		}); err != nil {
			return err
		}
		p.setResult(h, "Nothing was stocked yet; it will be stocked on the new volume.")
		return nil
	}
	if e.Internal.Path == "" {
		pe := problem.NotImplemented()
		pe.Detail = "Models live in Ollama's store and can't be moved one at a time yet."
		return pe
	}
	srcRoot, ok := p.cfg.Volumes.Root(st.FromVolumeID)
	if !ok {
		return problem.Conflict("volume_offline", "The volume holding this entry is not mounted.")
	}
	dstRoot, ok := p.cfg.Volumes.Root(st.VolumeID)
	if !ok {
		return problem.Conflict("volume_offline", "The target volume is not mounted.")
	}
	src := filepath.Join(srcRoot, e.Internal.Path)
	staging := p.stagingDir(dstRoot, h.doc.ID)
	size := dirSize(src)

	err = p.phase(h, model.PhasePreflight, gateLocal, func() error {
		vol, _ := p.cfg.Volumes.Get(st.VolumeID)
		avail := vol.FreeBytes - vol.ReserveBytes - p.inflight(h, st.VolumeID)
		if size > avail {
			p.setState(h, func(s *jobState) { s.NoSpace = true })
			name := vol.Name
			if name == "" {
				name = st.VolumeID
			}
			return skip{fmt.Sprintf("Skipped: needs %s more on %s", preflight.FormatBytes(size-avail), name)}
		}
		p.setState(h, func(s *jobState) { s.NeedBytes, s.ExpectBytes = size, size })
		return nil
	})
	if err != nil {
		return err
	}
	err = p.phase(h, model.PhaseDownload, gateLocal, func() error {
		_ = os.RemoveAll(staging)
		if err := os.MkdirAll(staging, 0o755); err != nil {
			return err
		}
		return copyTree(ctx, src, staging, p.progress(h, model.PhaseDownload))
	})
	if err != nil {
		return err
	}
	err = p.phase(h, model.PhaseVerify, gateLocal, func() error {
		recorded := map[string]volumes.InventoryFile{}
		for _, f := range p.recordedFiles(srcRoot, e) {
			recorded[f.Name] = f
		}
		known := map[string]string{}
		for name, f := range recorded {
			known[name] = f.SHA256
		}
		files, err := sealDir(ctx, staging, known, p.progress(h, model.PhaseVerify))
		if err != nil {
			return err
		}
		for _, f := range files {
			if r, ok := recorded[f.Name]; ok && r.Bytes >= 0 && r.Bytes != f.Bytes {
				return problem.Internal(fmt.Sprintf("The copy of %s is %d bytes; %d were recorded.", f.Name, f.Bytes, r.Bytes))
			}
		}
		if got := dirSize(staging); got != size {
			return problem.Internal(fmt.Sprintf("The copy holds %d bytes; the original %d.", got, size))
		}
		p.setState(h, func(s *jobState) { s.Files = files })
		return nil
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	files := p.state(h).Files
	next := func(prev served) served {
		n := prev
		n.VolumeID = st.VolumeID
		n.Path = versionPath(dstRoot, it, e.ID, deref(prev.Version), "")
		if prev.Inventory != nil {
			m := *prev.Inventory
			m.Path = n.Path
			m.Files = files
			n.Inventory = &m
		} else {
			n.Inventory = inventoryEntry(e.ID, it, n, files, p.now())
		}
		return n
	}
	if err := p.swapIn(h, it, nil, p.env(""), core.Request{Item: it}, staging, next); err != nil {
		return err
	}
	p.setResult(h, "Moved.")
	return nil
}

// runRemove stops serving an entry, deletes its files and its record. It is not cancellable once started.
func (p *Pipeline) runRemove(h *handle) error {
	ctx := context.WithoutCancel(h.ctx)
	e, err := p.getEntry(ctx, h.doc.StockID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return p.phase(h, model.PhaseCleanup, gateLocal, func() error {
		it, _ := p.anyItem(e.ItemID)
		root, mounted := p.cfg.Volumes.Root(e.VolumeID)
		if _, known := p.cfg.Volumes.Get(e.VolumeID); known && !mounted {
			return problem.Conflict("volume_offline", "The volume holding this entry is not mounted.")
		}
		p.servMu.Lock()
		if svc := p.cfg.Services.For(it); svc != nil && e.Version != nil {
			srv := p.servedFor(e, it, p.servedOf(e))
			if srv.Dir == "" {
				srv.Dir = p.active[e.ID]
			}
			if err := svc.Deactivate(ctx, srv); err != nil {
				p.logf(h.doc.ID, "warn", "The service didn't stop serving it cleanly: %v", err)
			}
		}
		delete(p.active, e.ID)
		p.servMu.Unlock()
		if it != nil && e.Version != nil && e.Internal.Path == "" {
			if a, err := p.cfg.Registry.Adapter(it.Source.Adapter); err == nil {
				if ext, ok := a.(core.ExternalStore); ok {
					if req, err := p.request(it, e.Variant, e.Params); err == nil {
						if err := ext.RemoveVersion(ctx, p.env(""), req, *e.Version); err != nil {
							p.logf(h.doc.ID, "warn", "Couldn't remove it from the external store: %v", err)
						}
					}
				}
			}
		}
		if mounted {
			for _, rel := range []string{e.Internal.Path, e.Internal.PreviousPath} {
				if rel == "" {
					continue
				}
				dir := filepath.Join(root, rel)
				if parent := filepath.Dir(dir); filepath.Base(parent) == e.ID {
					dir = parent
				}
				if err := os.RemoveAll(dir); err != nil {
					return err
				}
			}
			if err := volumes.UpdateInventory(root, func(m *volumes.Inventory) error {
				delete(m.Entries, e.ID)
				return nil
			}); err != nil {
				return err
			}
		}
		p.entryMu.Lock()
		err := p.cfg.DB.Delete(ctx, store.KindStock, e.ID)
		p.entryMu.Unlock()
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		_ = p.cfg.DB.DeletePrefix(ctx, store.KindHistory, e.ID+"/")
		p.publish(events.StockRemoved, map[string]string{"stock_id": e.ID})
		if p.cfg.Alerts != nil {
			subj := model.Subject{StockID: e.ID, ItemID: e.ItemID}
			p.cfg.Alerts.Resolve(ctx, alerts.RestockFailed, subj)
			p.cfg.Alerts.Resolve(ctx, alerts.RestockSkippedSpace, subj)
		}
		p.setResult(h, "Removed.")
		return nil
	})
}
