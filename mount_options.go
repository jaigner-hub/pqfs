//go:build linux || (windows && amd64 && !cgo)

package main

import (
	"errors"
	"flag"
	"io"
	"time"
)

type mountOptions struct {
	foreground, readOnly, compact, noCompact bool
	idle                                     time.Duration
}

func parseMount(args []string) (mountOptions, []string, error) {
	var opts mountOptions
	flags := flag.NewFlagSet("mount", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.BoolVar(&opts.foreground, "foreground", false, "")
	flags.BoolVar(&opts.readOnly, "read-only", false, "")
	flags.BoolVar(&opts.compact, "auto-compact", false, "")
	flags.BoolVar(&opts.noCompact, "no-auto-compact", false, "")
	flags.Func("idle-timeout", "", func(value string) error {
		duration, err := time.ParseDuration(value)
		if err != nil || duration <= 0 {
			return errors.New("expected a positive duration such as 15m")
		}
		opts.idle = duration
		return nil
	})
	if err := flags.Parse(args); err != nil {
		return opts, nil, err
	}
	if flags.NArg() != 2 && flags.NArg() != 3 {
		return opts, nil, errors.New("usage: " + mountUsage)
	}
	if opts.compact && (opts.noCompact || opts.readOnly) {
		return opts, nil, errors.New("conflicting compaction options")
	}
	return opts, flags.Args(), nil
}
