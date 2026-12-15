package stowplan

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/model"
	"github.com/atiannicelli/snug-harbor/harbord/internal/problem"
)

// Failure kinds of a size resolution that block a stow plan.
const (
	failNotFound    = "not_found"
	failCredentials = "credentials"
)

// sized is one resolved (or fallen back) download size.
type sized struct {
	Version  *string          `json:"version,omitempty"`
	Download int64            `json:"download"`
	Accuracy string           `json:"accuracy"`
	Fallback bool             `json:"fallback"`
	Files    []model.SizeFile `json:"files,omitempty"`
	Fail     string           `json:"fail,omitempty"`
	Err      *model.Problem   `json:"error,omitempty"`
	At       time.Time        `json:"at"`
}

func sizeKey(supplyID, variant string, params model.Params) string {
	return supplyID + "|" + variant + "|" + canonical(params)
}

func accuracy(a string) string {
	if a == "exact" {
		return "exact"
	}
	return "estimate"
}

// fallback is the manifest's approximate stored size, used when the resolver can't run.
func fallback(it *manifest.Supply, variant string, err error) *sized {
	if errors.Is(err, core.ErrOffline) {
		err = problem.Offline("Snug Harbor is offline, so the manifest's estimate is used.")
	}
	s := &sized{Accuracy: "estimate", Fallback: true, Err: model.ProblemFrom(err)}
	if v, verr := it.Variant(variant); verr == nil {
		s.Download = DownloadFromStored(it.Size, v.ApproxBytes) + it.SourceCode.StowedBytes()
	}
	return s
}

// size resolves an item's latest download size, using the cache, the concurrency limit and the timeout.
func (p *StowPlanner) size(ctx context.Context, it *manifest.Supply, variant string, params model.Params, fresh bool) *sized {
	key := sizeKey(it.ID, variant, params)
	now := p.cfg.Now()
	p.mu.Lock()
	if c, ok := p.cache[key]; ok && !fresh && now.Sub(c.At) < p.cfg.CacheTTL {
		p.mu.Unlock()
		return c
	}
	p.mu.Unlock()
	select {
	case p.sem <- struct{}{}:
	case <-ctx.Done():
		return fallback(it, variant, ctx.Err())
	}
	defer func() { <-p.sem }()
	ctx, cancel := context.WithTimeout(ctx, p.cfg.ResolveTimeout)
	defer cancel()
	s := p.measure(ctx, it, variant, params)
	s.At = now
	if !s.Fallback && s.Fail == "" {
		p.mu.Lock()
		p.cache[key] = s
		p.mu.Unlock()
	}
	return s
}

func (p *StowPlanner) measure(ctx context.Context, it *manifest.Supply, variant string, params model.Params) *sized {
	var creds *core.Credentials
	if p.cfg.Credentials != nil {
		creds = p.cfg.Credentials(it.ID)
	}
	if len(it.Credentials) > 0 && creds == nil {
		return &sized{Fail: failCredentials, Accuracy: "estimate",
			Err: model.ProblemFrom(problem.New(422, "credentials_required", it.Title+" needs an account. Add its credentials first."))}
	}
	if p.cfg.Registry == nil {
		return fallback(it, variant, errors.New("no adapters"))
	}
	ad, err := p.cfg.Registry.Adapter(it.Source.Adapter)
	if err != nil {
		return fallback(it, variant, err)
	}
	cfg, err := it.ResolvedSource(variant)
	if err != nil {
		return fallback(it, variant, err)
	}
	if p.cfg.Manifest != nil {
		params = p.cfg.Manifest().RegionParams(params)
	}
	req := core.Request{Item: it, Variant: variant, Config: cfg, Params: params, Credentials: creds}
	env := p.cfg.Env()
	v, err := ad.Check(ctx, env, req)
	if err == nil && v == nil {
		err = errors.New("the adapter returned no version")
	}
	if err != nil {
		return p.failed(it, variant, err)
	}
	s := &sized{Version: model.Ptr(v.ID), Accuracy: "exact"}
	if r, ok := p.cfg.Registry.Resolvers[it.Size.Resolver]; ok {
		sz, err := r.Resolve(ctx, env, req, v)
		if err != nil {
			f := p.failed(it, variant, err)
			f.Version = s.Version
			return f
		}
		s.Download, s.Accuracy, s.Files = sz.DownloadBytes+it.SourceCode.StowedBytes(), accuracy(sz.Accuracy), sz.Files
		return s
	}
	for _, f := range v.Files {
		if f.Bytes < 0 {
			fb := fallback(it, variant, nil)
			fb.Version = s.Version
			return fb
		}
		s.Download += f.Bytes
		s.Files = append(s.Files, model.SizeFile{Name: f.Name, Bytes: f.Bytes, URL: f.URL})
	}
	s.Download += it.SourceCode.StowedBytes()
	s.Accuracy = accuracy(it.Size.Accuracy)
	return s
}

func (p *StowPlanner) failed(it *manifest.Supply, variant string, err error) *sized {
	switch {
	case errors.Is(err, core.ErrCredentials):
		return &sized{Fail: failCredentials, Accuracy: "estimate",
			Err: model.ProblemFrom(problem.New(422, "credentials_required", it.Title+" needs an account: "+err.Error()))}
	case errors.Is(err, core.ErrNotFound):
		return &sized{Fail: failNotFound, Accuracy: "estimate",
			Err: model.ProblemFrom(problem.New(502, "resolve_failed", it.Title+" wasn't found at its source: "+err.Error()))}
	}
	if !errors.Is(err, core.ErrOffline) {
		p.log.Warn("size resolver failed; using the manifest estimate", "item", it.ID, "err", err)
	}
	return fallback(it, variant, err)
}

// Resolve measures one item's latest version without changing anything (POST /manifest/supplies/{id}/resolve).
func (p *StowPlanner) Resolve(ctx context.Context, supplyID, variant string, params model.Params) (*model.SizeResolution, error) {
	snap := p.cfg.Manifest()
	it, ok := snap.Supply(supplyID)
	if !ok {
		return nil, problem.NotFound("No such supply.")
	}
	if variant == "" {
		variant = it.DefaultVariant
	}
	v, err := it.Variant(variant)
	if err != nil {
		return nil, problem.InvalidParams("No such variant.", field("/variant", "No such variant."))
	}
	s := p.size(ctx, it, variant, params, false)
	if s.Fail != "" {
		return nil, problem.New(s.Err.Status, s.Err.Code, s.Err.Detail)
	}
	out := &model.SizeResolution{SupplyID: it.ID, Variant: variant, Version: s.Version, DownloadBytes: s.Download,
		StoredBytes: it.Size.Stored(s.Download), TransientBytes: it.Size.Transient(s.Download), Accuracy: s.Accuracy,
		Fallback: s.Fallback, ResolvedAt: s.At.UTC(), Files: s.Files}
	if s.Fallback {
		out.Version = nil
	}
	if it.Model != nil && v.RAMBytes > 0 {
		out.RAMBytes = model.Ptr(v.RAMBytes)
	}
	return out, nil
}

// Recheck is the stow plan before a resupply: it sizes the version the adapter found and checks that the dock can
// hold it next to the live copy, keeping the reserve. inflight is space other running jobs on the dock still need.
// With v nil it re-resolves the item. A failing check carries a reason like "needs 12.4 GB more on HarborA".
func (p *StowPlanner) Recheck(ctx context.Context, e *model.StoreEntry, req core.Request, v *core.Version, inflight int64) (RecheckResult, error) {
	it := req.Item
	if it == nil {
		return RecheckResult{}, errors.New("recheck: no supply")
	}
	w, err := p.world(ctx)
	if err != nil {
		return RecheckResult{}, err
	}
	vol := w.volByID[e.DockID]
	if !usable(vol) {
		return RecheckResult{Reason: "The dock holding it is offline."}, nil
	}
	var download int64 = -1
	acc := "exact"
	if v != nil && p.cfg.Registry != nil {
		if r, ok := p.cfg.Registry.Resolvers[it.Size.Resolver]; ok {
			rctx, cancel := context.WithTimeout(ctx, p.cfg.ResolveTimeout)
			sz, err := r.Resolve(rctx, p.cfg.Env(), req, v)
			cancel()
			if err == nil {
				download, acc = sz.DownloadBytes, accuracy(sz.Accuracy)
			}
		}
		if download < 0 {
			var sum int64
			for _, f := range v.Files {
				if f.Bytes < 0 {
					sum = -1
					break
				}
				sum += f.Bytes
			}
			download = sum
		}
		if download >= 0 {
			download += it.SourceCode.StowedBytes()
		}
	}
	if download < 0 {
		s := p.size(ctx, it, req.Variant, req.Params, v == nil)
		download, acc = s.Download, s.Accuracy
	}
	stored := it.Size.Stored(download)
	transient := it.Size.Transient(download)
	res := RecheckSpace(RecheckInput{FreeBytes: vol.FreeBytes, ReserveBytes: w.reserve(vol), InflightBytes: inflight,
		NewStored: stored, NewTransient: transient})
	res.DownloadBytes, res.Accuracy = download, acc
	if !res.OK {
		res.Reason = fmt.Sprintf("needs %s more on %s", FormatBytes(res.ShortBytes), vol.Name)
	}
	return res, nil
}
