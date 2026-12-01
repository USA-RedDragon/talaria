//go:build bpfgen

package bpfobj

//go:generate go tool bpf2go -tags linux -cc clang -cflags "-O2 -g -mcpu=v3 -Wall -Werror" -target bpfel -go-package bpfobj Fstrack ../bpf/fstrack.bpf.c -- -I../bpf/include -I../bpf
