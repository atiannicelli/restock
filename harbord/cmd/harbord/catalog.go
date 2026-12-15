package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"aead.dev/minisign"

	"github.com/atiannicelli/snug-harbor/harbord/internal/manifest"
	"github.com/atiannicelli/snug-harbor/harbord/internal/regions"
)

// catalogCmd implements "harbord catalog build|keygen|verify|regions", used by CI to publish the catalog and by
// packaging to bundle it.
func catalogCmd(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: harbord catalog build|keygen|verify|regions [flags]")
		return 2
	}
	switch args[0] {
	case "regions":
		return regionsCmd(args[1:])
	case "build":
		fs := flag.NewFlagSet("catalog build", flag.ContinueOnError)
		src := fs.String("src", "catalog", "repository catalog/ directory")
		out := fs.String("out", "dist/catalog", "output directory")
		key := fs.String("key", "", "minisign secret key file to sign with (optional)")
		commit := fs.String("commit", "", "source commit to record")
		regionsPath := fs.String("regions", "", "regions.json to copy and sign (optional)")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		f, err := manifest.LoadDir(*src)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		f.BuiltAt = time.Now().UTC().Truncate(time.Second)
		f.Version = f.BuiltAt.Format(manifest.VersionLayout)
		f.Commit = *commit
		b, err := json.Marshal(f)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.MkdirAll(*out, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		files := map[string][]byte{"catalog.json": b}
		if *regionsPath != "" {
			rb, err := os.ReadFile(*regionsPath)
			if err == nil {
				var rf manifest.RegionsFile
				if rf, err = manifest.ParseRegions(rb); err == nil {
					err = regions.Validate(&rf)
				}
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", *regionsPath, err)
				return 1
			}
			files["regions.json"] = rb
		}
		var sk *minisign.PrivateKey
		if *key != "" {
			k, err := minisign.PrivateKeyFromFile(os.Getenv("MINISIGN_PASSWORD"), *key)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			sk = &k
		}
		for name, data := range files {
			if err := os.WriteFile(filepath.Join(*out, name), data, 0o644); err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if sk != nil {
				sig := minisign.SignWithComments(*sk, data, "snug-harbor "+name+" "+f.Version, "")
				if err := os.WriteFile(filepath.Join(*out, name+".minisig"), sig, 0o644); err != nil {
					fmt.Fprintln(os.Stderr, err)
					return 1
				}
			}
		}
		fmt.Printf("catalog %s: %d items, %d kits -> %s\n", f.Version, len(f.Supplies), len(f.Loadouts), *out)
		return 0
	case "keygen":
		fs := flag.NewFlagSet("catalog keygen", flag.ContinueOnError)
		out := fs.String("out", "snug-harbor-catalog", "write <out>.key and <out>.pub")
		if fs.Parse(args[1:]) != nil {
			return 2
		}
		pub, priv, err := minisign.GenerateKey(nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		enc, err := minisign.EncryptKey(os.Getenv("MINISIGN_PASSWORD"), priv)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// MarshalText gives the usual minisign layout: a comment line, then the key.
		pt, err := pub.MarshalText()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.WriteFile(*out+".key", enc, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if err := os.WriteFile(*out+".pub", append(bytes.TrimRight(pt, "\n"), '\n'), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(pub.String())
		return 0
	case "verify":
		flags := flag.NewFlagSet("catalog verify", flag.ContinueOnError)
		dir := flags.String("dir", "dist/catalog", "directory with catalog.json, regions.json and their .minisig files")
		pub := flags.String("pubkey", "", "minisign public key")
		if flags.Parse(args[1:]) != nil {
			return 2
		}
		for _, name := range []string{"catalog.json", "regions.json"} {
			data, err := os.ReadFile(filepath.Join(*dir, name))
			if errors.Is(err, fs.ErrNotExist) && name == "regions.json" {
				continue
			}
			if err == nil {
				var sig []byte
				if sig, err = os.ReadFile(filepath.Join(*dir, name+".minisig")); err == nil {
					err = manifest.Verify(*pub, data, sig)
				}
			}
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
				return 1
			}
		}
		fmt.Println("ok")
		return 0
	}
	fmt.Fprintln(os.Stderr, "unknown catalog command", args[0])
	return 2
}
