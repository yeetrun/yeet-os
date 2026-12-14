// Copyright (c) 2025 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yeetrun/yeet/pkg/db"
)

func TestBootMountsOnlyOwnedVMRoots(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("BASE", dir)
	fakeCommandInPath(t, "findmnt", `#!/bin/sh
test -e "$BASE/mounted" && test "$5" = pool/cloud && test "$7" = "$BASE/cloud"
`)
	fakeCommandInPath(t, "zfs", `#!/bin/sh
case "$1" in
    list) printf '%s/cloud\ton\tno\n' "$BASE";;
    mount) echo "$2" >> "$BASE/mounted";;
    *) exit 1;;
esac
`)
	raw := fmt.Sprintf(`{"DataVersion":%d,"Services":{
        "container":{"ServiceRootZFS":"pool/docker","ServiceRoot":"%s/docker"},
        "offline":{"VM":{},"ServiceRootZFS":"pool/moved","ServiceRoot":"%s/old"},
        "cloud":{"VM":{},"ServiceRootZFS":"pool/cloud","ServiceRoot":"%s/cloud"}
    }}`, db.CurrentDataVersion, dir, dir, dir)
	if err := os.WriteFile(filepath.Join(dir, "db.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		err := ResumeVMRestore(t.Context(), dir, dir)
		if err == nil || !strings.Contains(err.Error(), "offline") || strings.Contains(err.Error(), "container") || strings.Contains(err.Error(), `VM "cloud"`) {
			t.Fatalf("expected only the mismatched VM to fail: %v", err)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "mounted"))
	if err != nil || string(got) != "pool/cloud\n" {
		t.Fatalf("mounted %q: %v", got, err)
	}
}
