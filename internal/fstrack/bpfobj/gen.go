// Package bpfobj holds the compiled BPF programs of fstrack and their
// generated loader. Run go generate after changing ../bpf/fstrack.bpf.c;
// it needs clang with the bpf target.
package bpfobj

//go:generate go tool bpf2go -tags linux -cc clang -cflags "-O2 -g -mcpu=v3 -Wall -Werror" -target bpfel -go-package bpfobj Fstrack ../bpf/fstrack.bpf.c -- -I../bpf/include -I../bpf
