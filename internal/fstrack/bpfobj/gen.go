// Package bpfobj holds the compiled BPF programs of fstrack and their
// generated loader. The objects are committed, so builds need no clang.
// After changing ../bpf/fstrack.bpf.c, regenerate them with clang and
// llvm-strip installed:
//
//	go generate -tags bpfgen ./internal/fstrack/bpfobj
package bpfobj
