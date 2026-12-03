package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/tools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const version = "0.1.0"

const instructions = `pinhole is a read-only PostgreSQL inspector.
Use list_tables, then describe_table, then query. Writes are impossible by design:
every statement runs in a rolled-back read-only transaction under a SELECT-only role.
Never attempt INSERT/UPDATE/DELETE/DDL. If a schema change is needed, output the SQL
for the human to review and run. Always LIMIT, select only needed columns, and use
explain before heavy queries.`

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, logger); err != nil {
		logger.Error("pinhole exited", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	dsn := os.Getenv("PINHOLE_DATABASE_URL")
	if strings.TrimSpace(dsn) == "" {
		return errString("PINHOLE_DATABASE_URL is required; inject it through the MCP client env, never a file in the repo")
	}
	red := db.NewRedactor(dsn)

	pool, err := db.Open(ctx, dsn)
	if err != nil {
		return errString("database connection failed (details redacted)")
	}
	defer pool.Close()

	role, err := db.VerifyReadOnly(ctx, pool, red)
	if err != nil {
		return red.Sanitize(err)
	}
	logger.Info("connected", "role", role, "read_only", true)

	runner := db.NewRunner(pool, red)
	svc := tools.NewService(runner, logger)
	server := mcp.NewServer(
		&mcp.Implementation{Name: "pinhole", Version: version},
		&mcp.ServerOptions{Instructions: instructions, Logger: logger},
	)
	svc.Register(server)

	logger.Info("serving", "transport", "stdio", "version", version)
	if err := server.Run(ctx, &mcp.StdioTransport{}); err != nil {
		return red.Sanitize(err)
	}
	return nil
}

type errString string

func (e errString) Error() string { return string(e) }
