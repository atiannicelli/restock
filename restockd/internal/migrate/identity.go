package migrate

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

const (
	idRangeLo = 400
	idRangeHi = 499
)

// ensureHarborIdentity creates the _harbor group and user, as the app's helper does for its account, unless they
// exist. When _restock exists, _harbor takes its numbers, so every file it owns is already _harbor's.
func ensureHarborIdentity(ctx context.Context, r *Report, opts Options) error {
	dscl := func(args ...string) (string, error) {
		return opts.Exec(ctx, "/usr/bin/dscl", append([]string{"."}, args...)...)
	}
	read := func(path, key string) (int, bool) {
		out, err := dscl("-read", path, key)
		if err != nil {
			return 0, false
		}
		return attrInt(out, key)
	}
	uid, haveUser := read("/Users/"+NewUser, "UniqueID")
	gid, haveGroup := read("/Groups/"+NewGroup, "PrimaryGroupID")
	if haveUser && haveGroup {
		r.stepf("user and group %s exist (uid %d, gid %d)", NewUser, uid, gid)
		return nil
	}
	oldUID, _ := read("/Users/"+OldUser, "UniqueID")
	oldGID, _ := read("/Groups/"+OldGroup, "PrimaryGroupID")
	usedU, err := usedIDs(dscl, "/Users", "UniqueID")
	if err != nil {
		return err
	}
	usedG, err := usedIDs(dscl, "/Groups", "PrimaryGroupID")
	if err != nil {
		return err
	}
	if !haveGroup {
		if gid, err = pickID(oldGID, usedG); err != nil {
			return err
		}
	}
	if !haveUser {
		if uid, err = pickID(oldUID, usedU); err != nil {
			return err
		}
	}
	r.stepf("create group %s (gid %d) and user %s (uid %d)", NewGroup, gid, NewUser, uid)
	if opts.DryRun {
		return nil
	}
	group, user := "/Groups/"+NewGroup, "/Users/"+NewUser
	if !haveGroup {
		for _, kv := range [][]string{{}, {"PrimaryGroupID", strconv.Itoa(gid)}, {"RealName", "Snug Harbor service"}, {"Password", "*"}} {
			if _, err := dscl(append([]string{"-create", group}, kv...)...); err != nil {
				return fmt.Errorf("create group %s: %w", NewGroup, err)
			}
		}
	}
	if !haveUser {
		for _, kv := range [][]string{{}, {"UniqueID", strconv.Itoa(uid)}, {"PrimaryGroupID", strconv.Itoa(gid)},
			{"RealName", "Snug Harbor service"}, {"NFSHomeDirectory", "/var/empty"}, {"UserShell", "/usr/bin/false"},
			{"Password", "*"}, {"IsHidden", "1"}} {
			if _, err := dscl(append([]string{"-create", user}, kv...)...); err != nil {
				return fmt.Errorf("create user %s: %w", NewUser, err)
			}
		}
	}
	if oldUID != 0 && oldUID == uid {
		r.warnf("%s shares uid %d with %s; once the new install works, remove it with: sudo dscl . -delete /Users/%s", NewUser, uid, OldUser, OldUser)
	}
	return nil
}

// pickID returns preferred when it is set (the old account's number, which the new account may share), else the first
// free number in the service range.
func pickID(preferred int, used map[int]bool) (int, error) {
	if preferred != 0 {
		return preferred, nil
	}
	for id := idRangeLo; id <= idRangeHi; id++ {
		if !used[id] {
			return id, nil
		}
	}
	return 0, fmt.Errorf("no free id between %d and %d", idRangeLo, idRangeHi)
}

func usedIDs(dscl func(args ...string) (string, error), dir, key string) (map[int]bool, error) {
	out, err := dscl("-list", dir, key)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	used := map[int]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if n, err := strconv.Atoi(f[len(f)-1]); err == nil {
			used[n] = true
		}
	}
	return used, nil
}

// attrInt reads "Key: 123" from dscl -read output.
func attrInt(out, key string) (int, bool) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.TrimSpace(k) == key {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			return n, err == nil
		}
	}
	return 0, false
}
