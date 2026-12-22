//go:build linux || (windows && amd64 && !cgo)

package main

import (
	"testing"
	"time"
)

func TestMountOptions(t *testing.T) {
	for _, args := range [][]string{{"--idle-timeout", "0s"}, {"--idle-timeout", "-1s"}, {"--idle-timeout", "broken"}, {"--read-only", "--auto-compact"}} {
		if _, _, err := parseMount(append(args, "key", "box", "mnt")); err == nil {
			t.Fatal("accepted invalid options", args)
		}
	}
	opts, _, err := parseMount([]string{"--read-only", "--idle-timeout", "15m", "key", "box", "mnt"})
	if err != nil || !opts.readOnly || opts.idle != 15*time.Minute {
		t.Fatal("unexpected options", err)
	}
}
