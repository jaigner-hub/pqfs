package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

func promptPassword(label string) (pass []byte, err error) {
	in, err := os.OpenFile("CONIN$", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("passphrase requires a Windows console")
	}
	defer in.Close()
	out, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	defer out.Close()
	h := windows.Handle(in.Fd())
	var mode uint32
	if err = windows.GetConsoleMode(h, &mode); err != nil {
		return nil, err
	}
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	hidden := (mode | windows.ENABLE_LINE_INPUT | windows.ENABLE_PROCESSED_INPUT) &^ windows.ENABLE_ECHO_INPUT
	if err = windows.SetConsoleMode(h, hidden); err != nil {
		return nil, err
	}
	defer func() {
		if restore := windows.SetConsoleMode(h, mode); restore != nil {
			clear(pass)
			pass = nil
			err = restore
		}
		fmt.Fprintln(out)
	}()
	if _, err = fmt.Fprint(out, label); err != nil {
		return nil, err
	}
	var line []uint16
	defer func() { clear(line) }()
	var buf [256]uint16
	defer clear(buf[:])
	for {
		var n uint32
		if err = windows.ReadConsole(h, &buf[0], uint32(len(buf)), &n, nil); err != nil {
			return nil, err
		}
		select {
		case <-interrupts:
			return nil, errors.New("passphrase entry interrupted")
		default:
		}
		if n == 0 {
			return nil, errors.New("passphrase entry interrupted")
		}
		for _, c := range buf[:n] {
			if c == '\n' {
				if len(line) > 0 && line[len(line)-1] == '\r' {
					line = line[:len(line)-1]
				}
				return []byte(string(utf16.Decode(line))), nil
			}
			line = append(line, c)
		}
	}
}
