package main

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
)

func TestNewHTTPServer_HardenedTimeouts(t *testing.T) {
	srv := newHTTPServer("8080", http.NewServeMux())

	assert.Equal(t, ":8080", srv.Addr)
	assert.Equal(t, 5*time.Second, srv.ReadHeaderTimeout)
	assert.Equal(t, 15*time.Second, srv.ReadTimeout)
	assert.Equal(t, 15*time.Second, srv.WriteTimeout)
	assert.Equal(t, 60*time.Second, srv.IdleTimeout)
	assert.Equal(t, 1<<20, srv.MaxHeaderBytes)
}

func TestWaitForShutdown_CancelsAndDrainsWorkers(t *testing.T) {
	srv := newHTTPServer("0", http.NewServeMux())
	ctx, cancel := context.WithCancel(context.Background())

	var stopped atomic.Bool
	var wg sync.WaitGroup
	startWorker(&wg, func() {
		<-ctx.Done()
		stopped.Store(true)
	})

	errCh := make(chan error, 1)
	errCh <- errors.New("simulated listener exit")

	waitForShutdown(srv, zerolog.Nop(), errCh, cancel, nil, nil, &wg)

	assert.True(t, stopped.Load(), "background worker should be cancelled and drained before return")
}
