package docks

import "testing"

// The dock folder is a file name on disk: the migrator renames <mount>/Restock to <mount>/SnugHarbor, so this must match
// it exactly. (A display name with a space here once made every drive look empty after the migration.)
func TestVolumeRootIsTheFolderTheMigratorProduces(t *testing.T) {
	for mnt, want := range map[string]string{
		"/System/Volumes/Data": "/Users/Shared/SnugHarbor",
		"/Volumes/Disko":       "/Volumes/Disko/SnugHarbor",
		"/Volumes/Travel SSD":  "/Volumes/Travel SSD/SnugHarbor",
	} {
		got, ok := volumeRoot(mnt)
		if !ok || got != want {
			t.Errorf("volumeRoot(%q) = %q, %v; want %q", mnt, got, ok, want)
		}
	}
	for _, mnt := range []string{"/", "/Volumes", "/Volumes/A/B", "/System/Volumes/VM", "/private/var"} {
		if got, ok := volumeRoot(mnt); ok {
			t.Errorf("volumeRoot(%q) = %q; harbord should not use this mount", mnt, got)
		}
	}
	if RootFolder != "SnugHarbor" {
		t.Errorf("RootFolder = %q", RootFolder)
	}
}
