// Package transport defines the startup boundary for messaging integrations.
package transport

import (
	"github.com/onionj/lili-agent/envs"
	"github.com/onionj/lili-agent/internal/agent"
	"github.com/onionj/lili-agent/internal/channel"
	"github.com/onionj/lili-agent/internal/safety"
	"github.com/onionj/lili-agent/internal/settings"
	"github.com/onionj/lili-agent/pkg/logger"
)

type Adapter interface {
	channel.Adapter
	Start(Ingress)
	Stop()
}

type Runtime struct {
	Env      *envs.Env
	Agent    *agent.Agent
	Settings *settings.Store
	Safety   *safety.Manager
	Logger   *logger.Logger
}

// A factory returns nil when its channel is disabled by configuration.
type Factory func(Runtime) (Adapter, error)
