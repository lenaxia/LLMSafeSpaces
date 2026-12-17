// Copyright (C) 2026 Michael Kao
// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import (
	"context"
	"testing"

	"github.com/go-redis/redis/v8"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/lenaxia/llmsafespaces/api/internal/handlers"
	"github.com/lenaxia/llmsafespaces/api/internal/logger"
	"github.com/lenaxia/llmsafespaces/api/internal/services/eventbroker"
	k8smocks "github.com/lenaxia/llmsafespaces/mocks/kubernetes"
	"github.com/lenaxia/llmsafespaces/pkg/board"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestBoardWiring_SessionHungPublisherInstalled — the round-2 review's
// production wiring pin (the D6 wake, tsk-gusty-henna-remembers).
//
// The production boot order is New() → Run(), and proxyHandler.Start()
// — the ONLY production broker mount — runs inside Run(). New()'s eager
// BoardEventPublisher evaluation therefore saw NO broker and returned
// nil, the construction-time install skipped, and the entire board
// event publisher chain (the subscription matcher, the engine, the
// reconciler, the generation-health store, and the D6 session-hung
// store) stayed unwired for the life of the process — every real
// escalation minted its row (Acted=true ⇒ "manager wake published")
// while no matcher consult, no outbox record, and no delivery ever
// happened. The e2e suite missed it because it hand-wires its own bus,
// bypassing exactly this gate.
//
// The fix: Run() re-evaluates AFTER Start()
// (installBoardEventChainPostStart) and installs the matcher-wrapped
// chain. This pin walks BOTH boot postures through that REAL post-Start
// method — the same re-evaluation and guards Run() executes — and
// asserts the session-hung store's publisher flips nil→installed across
// them. Born-red (mutation-verified): neuter the install's session-hung
// setter ⇒ leg 2 fails with the store still unwired (the pre-fix
// wiring: the store was never armed after Start); restore ⇒ green.
func TestBoardWiring_SessionHungPublisherInstalled(t *testing.T) {
	log, err := logger.New(false, "error", "json")
	require.NoError(t, err)

	proxyHandler, err := handlers.NewProxyHandler(
		k8smocks.NewMockKubernetesClient(), nopLogger{}, "default", nil, nullTestAdapter{})
	require.NoError(t, err)

	// The install pieces as New() constructs them (wiring-only: the
	// install never touches SQL — the setters are field writes, and the
	// v1 publisher touches the pool only from its drainer goroutine,
	// which sees no events here). The dead-DSN pool is the package's
	// precedent for a non-nil *pgxpool.Pool that never dials. The
	// subscription store is deliberately left nil: with no wake store
	// the install takes the no-matcher arm (the unwrapped chain), which
	// is exactly the arm the D6 wake's wiring edge needs — the
	// matcher-wrapped DB-backed path is the matcher suite's jurisdiction.
	pool, err := pgxpool.New(context.Background(),
		"postgres://nobody:nopass@127.0.0.1:1/none?sslmode=disable")
	require.NoError(t, err)
	app := &App{
		proxyHandler:          proxyHandler,
		logger:                log,
		ctx:                   context.Background(),
		boardPool:             pool,
		boardSvc:              board.NewService(nil, board.EngineConfig{}),
		boardReconciler:       board.NewReconciler(nil, board.EngineConfig{}),
		boardGenerationStore:  board.NewGenerationStore(nil),
		boardSessionHungStore: board.NewSessionHungStore(nil),
		boardSubRedis:         redis.NewClient(&redis.Options{Addr: "localhost:0"}),
	}
	require.False(t, app.boardSessionHungStore.PublisherInstalled(),
		"a freshly constructed store is unwired — the pin's baseline")

	// Leg 1 — the New()-era posture through the REAL post-Start method:
	// no broker mounted (production mounts inside Start), the
	// re-evaluation returns nil, and the install is a no-op. This is the
	// posture every production boot executed pre-fix — the store stayed
	// unwired for the life of the process.
	require.Nil(t, proxyHandler.BoardEventPublisher(nil, nil),
		"no broker mounted (pre-Start) ⇒ no publisher — the engine-dark skip")
	app.installBoardEventChainPostStart()
	assert.False(t, app.boardSessionHungStore.PublisherInstalled(),
		"a nil re-evaluation installs nothing — the pre-fix production posture")

	// Leg 2 — the Run() post-Start posture: Start() has mounted the
	// broker (SetUserBrokerForTest is the documented stand-in for that
	// mount — production creates the broker inside Start), the
	// re-evaluation resolves the v1 leg, and the install arms the chain.
	// THE ACCEPTANCE EDGE: the session-hung store's publisher is
	// non-nil after the same method Run() calls — the D6 wake is wired.
	proxyHandler.SetUserBrokerForTest(eventbroker.NewUserEventBroker())
	app.installBoardEventChainPostStart()
	assert.True(t, app.boardSessionHungStore.PublisherInstalled(),
		"the Run() post-Start install arms the session-hung store's publisher — "+
			"the D6 wake rides the SAME chain story transitions use; pre-fix this "+
			"stayed nil and every escalation logged \"published\" for a wake that "+
			"landed nowhere")
}

// TestBoardWiring_PostStartGuardsAndNilPublish — the wiring's refusal
// arms: the post-Start method's boot guards (the board engine's pieces
// absent ⇒ no install, no panic) and the shared install's nil-publisher
// guard (a nil publisher arms nothing).
func TestBoardWiring_PostStartGuardsAndNilPublish(t *testing.T) {
	log, err := logger.New(false, "error", "json")
	require.NoError(t, err)

	hungStore := board.NewSessionHungStore(nil)
	app := &App{
		boardSessionHungStore: hungStore,
		// proxyHandler, boardPool, boardSvc deliberately nil — the board
		// engine-off boot shape (New() leaves the fields zero).
		ctx: context.Background(),
	}
	app.installBoardEventChainPostStart()
	assert.False(t, hungStore.PublisherInstalled(),
		"the board engine off ⇒ the post-Start method no-ops without panicking")

	installBoardSubscriptionMatcherChain(context.Background(),
		boardMatcherInstallDeps{boardSessionHungStore: hungStore}, nil, log)
	assert.False(t, hungStore.PublisherInstalled(),
		"a nil publisher arms nothing — the engine-dark guard")
}
