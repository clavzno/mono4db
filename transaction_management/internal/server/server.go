// Package server assembles one node, it builds the pieces the node is made of,
// serves its HTTP API and frontend, and runs its restart procedure.
//
// # What is a Node?
//
// A Server holds one crud.Node (configuration, database pool and the ready
// flag), one twopc.Participant and one twopc.Coordinator. main creates it,
// serves Routes, then calls Run in the background.
//
// # Ready Flag
//
// The flag is false at startup. While it is false the node
//   - answers 503 on /internal/health, so peers treat it as down and log the
//     writes it misses,
//   - refuses user writes and votes NO to PREPARE,
//   - does not answer reads from its own data, forwarding them instead.
//
// It still serves /internal/log, /internal/2pc/status, commit and abort, which
// other nodes need in order to recover.
package server

import (
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"

	"transaction_management/internal/config"
	"transaction_management/internal/crud"
	"transaction_management/internal/ddbms/twopc"
)

// Server is one running node.
type Server struct {
	node        crud.Node
	participant *twopc.Participant
	coordinator *twopc.Coordinator
}

// New builds the node described by cfg on top of pool. It is not ready until
// Run has finished the restart procedure.
func New(cfg *config.Config, pool *pgxpool.Pool) *Server {
	node := crud.Node{Cfg: cfg, Pool: pool, Ready: new(atomic.Bool)}
	participant := &twopc.Participant{Self: cfg.Self, Pool: pool, Ready: node.Ready}
	return &Server{
		node:        node,
		participant: participant,
		coordinator: crud.NewCoordinator(node, participant),
	}
}
