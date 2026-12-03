package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/developer/pinhole/internal/db"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Service exposes the pinhole tools and writes one structured audit record per
// call. The audit log never contains the DSN: the runner already redacts every
// database error it returns.
type Service struct {
	Runner *db.Runner
	Log    *slog.Logger
}

// NewService wires a runner and its audit logger.
func NewService(runner *db.Runner, log *slog.Logger) *Service {
	return &Service{Runner: runner, Log: log}
}

// Register adds all four tools to the MCP server.
func (s *Service) Register(server *mcp.Server) {
	mcp.AddTool(server, tool("query",
		"Run exactly one read-only SQL statement (SELECT/WITH/VALUES) and return columns plus rows as JSON. "+
			"Executed in a rolled-back read-only transaction with a 15s statement timeout and a row limit "+
			"(default 200, hard cap 1000). Writes, DDL, COPY, DO, CALL, multiple statements and dangerous "+
			"functions are rejected. Use LIMIT and select only the columns you need.",
	), s.query)

	mcp.AddTool(server, tool("list_tables",
		"List tables and views (schema, name, type, estimated row count from pg_class). "+
			"Optionally filter by schema. Start here, then call describe_table.",
	), s.listTables)

	mcp.AddTool(server, tool("describe_table",
		"Describe one table or view: columns with types and nullability, primary/foreign key and other "+
			"constraints, and indexes. Call before writing a query so you use the right columns and indexes.",
	), s.describeTable)

	mcp.AddTool(server, tool("explain",
		"Inspect the query plan for one SELECT/WITH statement using EXPLAIN (FORMAT JSON), never ANALYZE. "+
			"Use it to check index usage before running a heavy query.",
	), s.explain)
}

func tool(name, description string) *mcp.Tool {
	return &mcp.Tool{
		Name:        name,
		Description: description,
		Annotations: &mcp.ToolAnnotations{
			Title:          name,
			ReadOnlyHint:   true,
			IdempotentHint: true,
		},
	}
}

type queryInput struct {
	SQL   string `json:"sql" jsonschema:"exactly one SELECT/WITH/VALUES statement"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum rows to return (default 200, hard cap 1000)"`
}

func (s *Service) query(ctx context.Context, _ *mcp.CallToolRequest, in queryInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if strings.TrimSpace(in.SQL) == "" {
		err := fmt.Errorf("sql is required")
		s.audit("query", in.SQL, start, nil, err)
		return nil, nil, err
	}
	res, err := s.Runner.Query(ctx, in.SQL, in.Limit)
	s.audit("query", in.SQL, start, res, err)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(res)
}

type listTablesInput struct {
	Schema string `json:"schema,omitempty" jsonschema:"optional schema name; omit for all non-system schemas"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum rows to return (default 200, hard cap 1000)"`
}

func (s *Service) listTables(ctx context.Context, _ *mcp.CallToolRequest, in listTablesInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	res, err := s.Runner.ListTables(ctx, in.Schema, in.Limit)
	s.audit("list_tables", db.ListTablesSQL, start, res, err)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(res)
}

type describeTableInput struct {
	Schema string `json:"schema,omitempty" jsonschema:"schema name (default public)"`
	Table  string `json:"table" jsonschema:"table or view name"`
}

func (s *Service) describeTable(ctx context.Context, _ *mcp.CallToolRequest, in describeTableInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	schema := in.Schema
	if schema == "" {
		schema = "public"
	}
	sql := strings.Join([]string{db.DescribeColumnsSQL, db.DescribeConstraintsSQL, db.DescribeIndexesSQL}, "\n")
	if strings.TrimSpace(in.Table) == "" {
		err := fmt.Errorf("table is required")
		s.audit("describe_table", sql, start, nil, err)
		return nil, nil, err
	}
	desc, err := s.Runner.DescribeTable(ctx, schema, in.Table)
	s.audit("describe_table", sql, start, nil, err)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(desc)
}

type explainInput struct {
	SQL string `json:"sql" jsonschema:"exactly one SELECT/WITH statement to explain"`
}

func (s *Service) explain(ctx context.Context, _ *mcp.CallToolRequest, in explainInput) (*mcp.CallToolResult, any, error) {
	start := time.Now()
	if strings.TrimSpace(in.SQL) == "" {
		err := fmt.Errorf("sql is required")
		s.audit("explain", in.SQL, start, nil, err)
		return nil, nil, err
	}
	res, err := s.Runner.Explain(ctx, in.SQL)
	s.audit("explain", in.SQL, start, res, err)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(res)
}

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, nil, fmt.Errorf("encode result: %s", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(b)}},
	}, nil, nil
}

func (s *Service) audit(toolName, sql string, start time.Time, res *db.Result, err error) {
	rows := 0
	truncated := false
	if res != nil {
		rows = res.RowCount
		truncated = res.Truncated
	}
	errText := ""
	if err != nil {
		errText = err.Error() // already redacted by the runner
	}
	s.Log.Info("tool_call",
		"tool", toolName,
		"sql", sql,
		"duration_ms", time.Since(start).Milliseconds(),
		"rows", rows,
		"truncated", truncated,
		"error", errText,
	)
}
