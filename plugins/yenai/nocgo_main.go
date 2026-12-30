//go:build !cgo

package main

// Without cgo this module still compiles and tests its protocol logic; a
// c-shared library requires CGO_ENABLED=1 and a C compiler (gcc/clang).
func main() {}
