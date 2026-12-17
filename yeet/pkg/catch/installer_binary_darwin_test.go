// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"os"
	"testing"
)

func TestBinaryReplacementAfterRollback(t *testing.T) {
	testBinaryReplacementAfterRollback(t, func(t *testing.T, path string) func() {
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return func() {
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("credential replaced or modified")
			}
		}
	})
}
