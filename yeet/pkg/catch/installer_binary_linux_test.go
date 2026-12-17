// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package catch

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
)

func TestBinaryReplacementAfterRollback(t *testing.T) {
	testBinaryReplacementAfterRollback(t, watchBinaryCredential)
}

func watchBinaryCredential(t *testing.T, cred string) func() {
	t.Helper()
	watcher, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(watcher) })
	if _, err := unix.InotifyAddWatch(watcher, cred, unix.IN_OPEN|unix.IN_MODIFY|unix.IN_DELETE_SELF); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := unix.Read(watcher, make([]byte, 4096)); !errors.Is(err, unix.EAGAIN) {
			t.Fatalf("deployment touched credential file: %v", err)
		}
	}
}
