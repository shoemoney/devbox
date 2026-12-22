//go:build !unix

package main

import "os"

func chownLike(string, os.FileInfo) {}

func diskFree(string) (uint64, bool) { return 0, false }
