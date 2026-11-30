//go:build windows

package ui

import (
	"context"
	"testing"
	"time"
)

func TestWaitFor(t *testing.T) {
	n := 0
	if !waitFor(context.Background(), time.Millisecond, func() bool { n++; return n == 3 }) || n != 3 {
		t.Fatalf("want ready on 3rd poll, got %d polls", n)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if waitFor(ctx, time.Hour, func() bool { return false }) {
		t.Fatal("cancelled context must stop the wait")
	}
}
