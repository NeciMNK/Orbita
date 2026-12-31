package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/NeciMNK/orbita/internal/edgeproxy"
)

type countingApplier struct {
	calls  int
	cancel context.CancelFunc
}

func (a *countingApplier) Apply(context.Context, edgeproxy.Files, func() error) error {
	if a.calls++; a.calls == 5 {
		a.cancel()
	}
	if a.calls < 4 {
		return errors.New("no certificate")
	}
	return nil
}

func TestRunEdgeProxyRepeatsFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var log bytes.Buffer
	applier := &countingApplier{cancel: cancel}
	render := func() (edgeproxy.Files, error) { return edgeproxy.Disabled(), nil }
	runEdgeProxy(ctx, applier, render, time.Millisecond, slog.New(slog.NewTextHandler(&log, nil)))
	if applier.calls != 5 {
		t.Errorf("got %d attempts, want 5", applier.calls)
	}
	if n := strings.Count(log.String(), "no certificate"); n != 1 {
		t.Errorf("the same error was logged %d times", n)
	}
}
