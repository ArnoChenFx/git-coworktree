//go:build darwin

package reflink

import "testing"

func TestNativeXattrFS(t *testing.T) {
	t.Parallel()

	for fstype, want := range map[string]bool{
		"apfs": true, "hfs": true,
		"msdos": false, "exfat": false, "smbfs": false, "nfs": false, "webdav": false, "ufs": false,
		"cd9660": false, "autofs": false, "devfs": false, "": false, "APFS": false,
	} {
		if got := nativeXattrFS(fstype); got != want {
			t.Errorf("nativeXattrFS(%q) = %v, want %v", fstype, got, want)
		}
	}
}
