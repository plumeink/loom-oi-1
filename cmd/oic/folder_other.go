//go:build !windows

package main

import "io"

func consoleFolderPicker(io.Reader) func() (string, error) { return nil }
