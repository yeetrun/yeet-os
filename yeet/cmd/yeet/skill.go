// Copyright (c) 2026 AUTHORS All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
)

//go:embed agent-guide.md
var agentGuide string

func handleSkillShow(_ context.Context, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: yeet skill show")
	}
	_, err := io.WriteString(os.Stdout, agentGuide)
	return err
}
