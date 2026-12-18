// Package adapters registers harbord's source adapters and size resolvers.
package adapters

import (
	"context"
	"fmt"

	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/containerimage"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/fileset"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/github"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/hfmodels"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/httpfile"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/httpindex"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/kiwix"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/kolibri"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/ollama"
	"github.com/atiannicelli/snug-harbor/harbord/internal/adapters/overturetiles"
	"github.com/atiannicelli/snug-harbor/harbord/internal/core"
)

// Register adds the kiwix-opds, http-file, http-index, github-release, ollama-registry and overture-pmtiles
// adapters and their size resolvers to reg. Resolvers that need a version and are given none use the Check of the
// item's own adapter in reg.
func Register(reg *core.Registry) {
	reg.AddAdapter(kiwix.Adapter{})
	reg.AddAdapter(httpfile.Adapter{})
	reg.AddAdapter(httpindex.Adapter{})
	reg.AddAdapter(github.Adapter{})
	reg.AddAdapter(ollama.Adapter{})
	reg.AddAdapter(overturetiles.Adapter{})
	reg.AddAdapter(containerimage.Adapter{})
	reg.AddAdapter(hfmodels.Adapter{})
	reg.AddAdapter(kolibri.Adapter{})

	check := checkVia(reg)
	reg.AddResolver(kiwix.LengthResolver{Check: check})
	reg.AddResolver(httpfile.PinnedResolver{})
	reg.AddResolver(httpfile.HeadResolver{Check: check})
	reg.AddResolver(httpfile.HeadResolver{RangeOnly: true, Check: check})
	reg.AddResolver(httpindex.FieldResolver{Check: check})
	reg.AddResolver(github.AssetResolver{Check: check})
	reg.AddResolver(ollama.ManifestResolver{})
	reg.AddResolver(overturetiles.DryRunResolver{Check: check})
	reg.AddResolver(containerimage.ManifestResolver{})
	reg.AddResolver(hfmodels.TreeResolver{})
	reg.AddResolver(kolibri.StudioResolver{})
}

func checkVia(reg *core.Registry) fileset.CheckFunc {
	return func(ctx context.Context, env *core.Env, req core.Request) (*core.Version, error) {
		if req.Item == nil {
			return nil, fmt.Errorf("no item to check")
		}
		a, err := reg.Adapter(req.Item.Source.Adapter)
		if err != nil {
			return nil, fmt.Errorf("%w: %q", err, req.Item.Source.Adapter)
		}
		return a.Check(ctx, env, req)
	}
}
