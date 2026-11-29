package main

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestServerShutdownTimeout(t *testing.T) {
	require.Equal(t, 5*time.Second, serverShutdownTimeout(nil))
	require.Equal(t, 5*time.Second, serverShutdownTimeout(&config.Config{}))
	cfg := &config.Config{}
	cfg.Server.ShutdownTimeout = 600
	require.Equal(t, 10*time.Minute, serverShutdownTimeout(cfg))
}
