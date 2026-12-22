//go:build windows && (cgo || !amd64)

package main

import "errors"

const mountCommands = ""

func mountCommand([]string) error {
	return errors.New("Windows mounts require the x64 build with CGO_ENABLED=0")
}
