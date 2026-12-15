package search

import (
	"context"
	"errors"
	"path"
	"path/filepath"

	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// ServiceID is the catalog serve.service name of the search index.
const ServiceID = "search"

// Service activates stocked search indexes in an Index.
type Service struct {
	Index *Index
}

// NewService returns the "search" core.Service for ix.
func NewService(ix *Index) *Service { return &Service{Index: ix} }

func (s *Service) ID() string { return ServiceID }

// Activate opens (or swaps in) the entry's search.sqlite.
func (s *Service) Activate(ctx context.Context, sv core.Served) error {
	p, err := indexPath(sv)
	if err != nil {
		return err
	}
	return s.Index.Open(sv.Entry.ID, p)
}

// Deactivate closes the entry's index.
func (s *Service) Deactivate(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("search: no stock entry")
	}
	return s.Index.Close(sv.Entry.ID)
}

// Health runs a trivial query on the entry's index.
func (s *Service) Health(ctx context.Context, sv core.Served) error {
	if sv.Entry == nil {
		return errors.New("search: no stock entry")
	}
	return s.Index.Ping(ctx, sv.Entry.ID)
}

func indexPath(sv core.Served) (string, error) {
	if sv.Entry == nil || sv.Dir == "" {
		return "", errors.New("search: no stock entry or version folder")
	}
	for _, f := range sv.Files {
		if path.Base(filepath.ToSlash(f)) == FileName {
			return filepath.Join(sv.Dir, filepath.FromSlash(f)), nil
		}
	}
	return filepath.Join(sv.Dir, FileName), nil
}
