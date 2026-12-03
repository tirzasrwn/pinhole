package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"

	"encoding/json"

	"github.com/developer/pinhole/internal/app"
	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/store"
	"github.com/developer/pinhole/internal/ui"
)

const version = "0.2.0"

const usageText = `ph — read-only PostgreSQL bridge for AI agents.

Usage:
  ph --list
  ph query <connection> <sql> [--limit N] [--table]
  ph tables <connection> [--schema S] [--limit N] [--table]
  ph describe <connection> [schema.]table [--schema S] [--table]
  ph explain <connection> <sql> [--table]
  ph ui [--addr 127.0.0.1:0] [--no-open]

Credentials live in connections/<name>.dsn (or $PH_CONNECTIONS_DIR).
Run "ph ui" once to add them. The AI never needs to read that directory.

Examples:
  ph ui
  ph query api "SELECT id, email FROM users ORDER BY id LIMIT 20"
  ph tables api --schema public
  ph describe api users
  ph explain api "SELECT * FROM users WHERE email = 'a@example.test'"
`

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, log))
}

func run(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		usage(stdout)
		return 0
	case "--list":
		return listConnections(stdout, stderr)
	case "query":
		return cmdQuery(args[1:], stdout, stderr, log)
	case "tables":
		return cmdTables(args[1:], stdout, stderr, log)
	case "describe":
		return cmdDescribe(args[1:], stdout, stderr, log)
	case "explain":
		return cmdExplain(args[1:], stdout, stderr, log)
	case "ui":
		return cmdUI(args[1:], stderr, log)
	default:
		fmt.Fprintf(stderr, "ph: unknown command %q\n", args[0])
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, usageText)
}

func connectionsDir() string {
	return os.Getenv("PH_CONNECTIONS_DIR")
}

func listConnections(stdout, stderr io.Writer) int {
	names, err := store.New(connectionsDir()).List()
	if err != nil {
		return fail(stderr, err)
	}
	for _, name := range names {
		fmt.Fprintln(stdout, name)
	}
	return 0
}

func cmdQuery(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(stderr)
	limit := fs.Int("limit", 0, "maximum rows (default 200, hard cap 1000)")
	table := fs.Bool("table", false, "render a human table instead of JSON")
	if err := fs.Parse(args); err != nil {
		return parseCode(err)
	}
	rest := fs.Args()
	if len(rest) < 2 {
		fmt.Fprintln(stderr, "usage: ph query <connection> <sql>")
		return 2
	}
	name, sql := rest[0], strings.Join(rest[1:], " ")
	return withConn(name, stderr, log, func(c *app.Conn) error {
		res, err := c.Query(context.Background(), sql, *limit)
		if err != nil {
			return err
		}
		return printResult(stdout, res, *table)
	})
}

func cmdTables(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("tables", flag.ContinueOnError)
	fs.SetOutput(stderr)
	schema := fs.String("schema", "", "schema filter (omit for all non-system schemas)")
	limit := fs.Int("limit", 0, "maximum rows (default 200, hard cap 1000)")
	table := fs.Bool("table", false, "render a human table instead of JSON")
	if err := fs.Parse(args); err != nil {
		return parseCode(err)
	}
	rest := fs.Args()
	if len(rest) != 1 {
		fmt.Fprintln(stderr, "usage: ph tables <connection> [--schema S]")
		return 2
	}
	return withConn(rest[0], stderr, log, func(c *app.Conn) error {
		res, err := c.Tables(context.Background(), *schema, *limit)
		if err != nil {
			return err
		}
		return printResult(stdout, res, *table)
	})
}

func cmdDescribe(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("describe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	schema := fs.String("schema", "public", "schema name")
	table := fs.Bool("table", false, "render a human table instead of JSON")
	if err := fs.Parse(args); err != nil {
		return parseCode(err)
	}
	rest := fs.Args()
	if len(rest) != 2 {
		fmt.Fprintln(stderr, "usage: ph describe <connection> [schema.]table")
		return 2
	}
	s, t := splitRelation(rest[1], *schema)
	return withConn(rest[0], stderr, log, func(c *app.Conn) error {
		desc, err := c.Describe(context.Background(), s, t)
		if err != nil {
			return err
		}
		return printDescription(stdout, desc, *table)
	})
}

func cmdExplain(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	fs.SetOutput(stderr)
	table := fs.Bool("table", false, "render a human table instead of JSON")
	if err := fs.Parse(args); err != nil {
		return parseCode(err)
	}
	rest := fs.Args()
	if len(rest) < 2 {
		fmt.Fprintln(stderr, "usage: ph explain <connection> <sql>")
		return 2
	}
	name, sql := rest[0], strings.Join(rest[1:], " ")
	return withConn(name, stderr, log, func(c *app.Conn) error {
		res, err := c.Explain(context.Background(), sql)
		if err != nil {
			return err
		}
		return printResult(stdout, res, *table)
	})
}

func cmdUI(args []string, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:0", "loopback address to serve on")
	noOpen := fs.Bool("no-open", false, "do not open a browser")
	if err := fs.Parse(args); err != nil {
		return parseCode(err)
	}
	s, err := ui.New(connectionsDir(), log)
	if err != nil {
		return fail(stderr, err)
	}
	if err := s.Run(*addr, !*noOpen); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func withConn(name string, stderr io.Writer, log *slog.Logger, fn func(*app.Conn) error) int {
	c, err := app.Open(context.Background(), connectionsDir(), name, log)
	if err != nil {
		return fail(stderr, err)
	}
	defer c.Close()
	if err := fn(c); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func parseCode(err error) int {
	if err == flag.ErrHelp {
		return 0
	}
	return 2
}

func fail(stderr io.Writer, err error) int {
	fmt.Fprintln(stderr, "ph:", err)
	return 1
}

func splitRelation(name, schema string) (string, string) {
	if i := strings.LastIndex(name, "."); i > 0 && i < len(name)-1 {
		return name[:i], name[i+1:]
	}
	return schema, name
}

func printResult(w io.Writer, res *db.Result, table bool) error {
	if !table {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(res)
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	if len(res.Columns) == 0 {
		fmt.Fprintln(tw, "(no columns)")
	} else {
		fmt.Fprintln(tw, strings.Join(res.Columns, "\t"))
		for _, row := range res.Rows {
			cells := make([]string, len(row))
			for i, v := range row {
				cells[i] = formatValue(v)
			}
			fmt.Fprintln(tw, strings.Join(cells, "\t"))
		}
	}
	if res.Truncated {
		fmt.Fprintf(tw, "\n(truncated: %s, row limit %d)\n", res.TruncationReason, res.RowLimit)
	}
	return tw.Flush()
}

func printDescription(w io.Writer, d *db.TableDescription, table bool) error {
	if !table {
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(d)
	}
	fmt.Fprintf(w, "%s.%s\n", d.Schema, d.Table)
	fmt.Fprintln(w, "\ncolumns:")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "  name\ttype\tnullable\tdefault")
	for _, c := range d.Columns {
		fmt.Fprintf(tw, "  %s\t%s\t%v\t%s\n", c.Name, c.DataType, c.Nullable, c.DefaultValue)
	}
	_ = tw.Flush()
	if len(d.Constraints) > 0 {
		fmt.Fprintln(w, "\nconstraints:")
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  type\tname\tdefinition")
		for _, c := range d.Constraints {
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", c.Type, c.Name, c.Definition)
		}
		_ = tw.Flush()
	}
	if len(d.Indexes) > 0 {
		fmt.Fprintln(w, "\nindexes:")
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		for _, i := range d.Indexes {
			fmt.Fprintf(tw, "  %s\t%s\n", i.Name, i.Definition)
		}
		_ = tw.Flush()
	}
	return nil
}

func formatValue(v any) string {
	if v == nil {
		return "NULL"
	}
	return fmt.Sprint(v)
}
