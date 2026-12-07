package main

import (
	"os"
	"testing"

	"github.com/ykfq/goterm/internal/zmodem"
)

func TestZZWriteCancelBytes(t *testing.T) {
	if err := os.WriteFile("/tmp/cancel.bin", zmodem.Cancel(), 0o644); err != nil {
		t.Fatal(err)
	}
	seq := make([]byte, 8)
	for i := range seq {
		seq[i] = 0x18
	}
	if err := os.WriteFile("/tmp/cancel_8can.bin", append(seq, zmodem.Cancel()...), 0o644); err != nil {
		t.Fatal(err)
	}
}
