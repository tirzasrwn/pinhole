package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/developer/pinhole/internal/app"
	"github.com/developer/pinhole/internal/db"
	"github.com/developer/pinhole/internal/elastic"
	"github.com/developer/pinhole/internal/store"
	"github.com/developer/pinhole/internal/ui"
)

const usageText = `ph — read-only data bridge for AI agents (PostgreSQL, Redis, Elasticsearch).

Usage:
  ph --list
  ph query <connection> <sql> [--limit N] [--table]
  ph tables <connection> [--schema S] [--limit N] [--table]
  ph describe <connection> [schema.]table [--schema S] [--table]
  ph explain <connection> <sql> [--table]
  ph decrypt <connection>

  ph redis <connection> <COMMAND> [args...]
  ph es <connection> indices
  ph es <connection> mapping <index>
  ph es <connection> count <index>
  ph es <connection> search <index> '<json>'
  ph es <connection> get <index> <id>

  ph ui [--addr 127.0.0.1:0] [--no-open]

Credentials live in connections/<name>.json (or $PH_CONNECTIONS_DIR).
Run "ph ui" once to add them. The AI never needs to read that directory.

Examples:
  ph ui
  ph query api "SELECT id, email FROM users ORDER BY id LIMIT 20"
  ph tables api --schema public
  ph describe api users
  ph explain api "SELECT * FROM users WHERE email = 'a@example.test'"
  ph decrypt api            # human only: prints stored credentials
  ph redis cache GET user:1
  ph es search search-index '{"query":{"match_all":{}},"size":20}'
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
	case "decrypt":
		return cmdDecrypt(args[1:], stdout, stderr)
	case "redis":
		return cmdRedis(args[1:], stdout, stderr, log)
	case "es":
		return cmdES(args[1:], stdout, stderr, log)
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

func connectionStore() *store.Store {
	return store.NewWithKey(connectionsDir(), store.DefaultKeyPath())
}

func listConnections(stdout, stderr io.Writer) int {
	st := connectionStore()
	names, err := st.List()
	if err != nil {
		return fail(stderr, err)
	}
	for _, name := range names {
		c, err := st.Read(name)
		if err != nil {
			fmt.Fprintf(stderr, "ph: warning: skipping %s: %v\n", name, err)
			continue
		}
		if c.Disabled {
			continue
		}
		fmt.Fprintf(stdout, "%s\t%s\n", name, c.Type)
	}
	return 0
}

func cmdQuery(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("query", flag.ContinueOnError)
	fs.SetOutput(stderr)
	limit := fs.Int("limit", 0, "maximum rows (default 200, hard cap 1000)")
	table := fs.Bool("table", false, "render a human table instead of JSON")
	flagArgs, rest := splitFlags(args, []string{"table"}, []string{"limit"})
	if err := fs.Parse(flagArgs); err != nil {
		return parseCode(err)
	}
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
	flagArgs, rest := splitFlags(args, []string{"table"}, []string{"schema", "limit"})
	if err := fs.Parse(flagArgs); err != nil {
		return parseCode(err)
	}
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
	flagArgs, rest := splitFlags(args, []string{"table"}, []string{"schema"})
	if err := fs.Parse(flagArgs); err != nil {
		return parseCode(err)
	}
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
	flagArgs, rest := splitFlags(args, []string{"table"}, nil)
	if err := fs.Parse(flagArgs); err != nil {
		return parseCode(err)
	}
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

func cmdDecrypt(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: ph decrypt <connection>")
		return 2
	}
	b, err := connectionStore().ReadRaw(args[0])
	if err != nil {
		return fail(stderr, err)
	}
	fmt.Fprintln(stderr, "ph: warning: printing stored credentials to stdout")
	if json.Valid(b) {
		var out bytes.Buffer
		if err := json.Indent(&out, b, "", "  "); err == nil {
			b = out.Bytes()
		}
	}
	if _, err := stdout.Write(b); err != nil {
		return fail(stderr, err)
	}
	if len(b) == 0 || b[len(b)-1] != '\n' {
		fmt.Fprintln(stdout)
	}
	return 0
}

func cmdRedis(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "usage: ph redis <connection> <COMMAND> [args...]")
		return 2
	}
	name, command, rest := args[0], args[1], args[2:]
	return withConn(name, stderr, log, func(c *app.Conn) error {
		res, err := c.RedisDo(context.Background(), command, rest...)
		if err != nil {
			return err
		}
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		return enc.Encode(res)
	})
}

func cmdES(args []string, stdout, stderr io.Writer, log *slog.Logger) int {
	if len(args) < 2 {
		fmt.Fprintln(stderr, "usage: ph es <connection> indices|mapping|count|search|get ...")
		return 2
	}
	name, op, rest := args[0], args[1], args[2:]
	return withConn(name, stderr, log, func(c *app.Conn) error {
		ctx := context.Background()
		var res any
		switch op {
		case "indices":
			r, err := c.ElasticIndices(ctx)
			if err != nil {
				return err
			}
			res = r
		case "mapping", "count":
			if len(rest) != 1 {
				return fmt.Errorf("usage: ph es <connection> %s <index>", op)
			}
			var err error
			if op == "mapping" {
				res, err = c.ElasticMapping(ctx, rest[0])
			} else {
				res, err = c.ElasticCount(ctx, rest[0])
			}
			if err != nil {
				return err
			}
		case "search":
			if len(rest) < 2 {
				return fmt.Errorf("usage: ph es <connection> search <index> '<json>'")
			}
			body := strings.Join(rest[1:], " ")
			if !json.Valid([]byte(body)) {
				return fmt.Errorf("search body is not valid JSON")
			}
			r, err := c.ElasticSearch(ctx, rest[0], []byte(body))
			if err != nil {
				return err
			}
			res = r
		case "get":
			if len(rest) != 2 {
				return fmt.Errorf("usage: ph es <connection> get <index> <id>")
			}
			r, err := c.ElasticGetDoc(ctx, rest[0], rest[1])
			if err != nil {
				return err
			}
			res = r
		default:
			return fmt.Errorf("unknown es command %q", op)
		}
		return printElastic(stdout, res)
	})
}

func printElastic(w io.Writer, v any) error {
	switch x := v.(type) {
	case *elastic.Response:
		if len(x.Body) == 0 {
			_, err := fmt.Fprintln(w, "{}")
			return err
		}
		_, err := fmt.Fprintln(w, string(x.Body))
		return err
	default:
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(v)
	}
}

func cmdUI(args []string, stderr io.Writer, log *slog.Logger) int {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:0", "loopback address to serve on")
	noOpen := fs.Bool("no-open", false, "do not open a browser")
	if err := fs.Parse(args); err != nil {
		return parseCode(err)
	}
	st := connectionStore()
	if err := st.EnsureKey(); err != nil {
		return fail(stderr, err)
	}
	s, err := ui.New(st, log)
	if err != nil {
		return fail(stderr, err)
	}
	if err := s.Run(*addr, !*noOpen); err != nil {
		return fail(stderr, err)
	}
	return 0
}

func withConn(name string, stderr io.Writer, log *slog.Logger, fn func(*app.Conn) error) int {
	c, err := app.Open(context.Background(), connectionStore(), name, log)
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

// splitFlags pulls known flags out of any position, so documented trailing
// flags work even though flag.FlagSet.Parse stops at the first positional.
// Unknown tokens stay positional. Exact known flag tokens inside multi-argument
// SQL are indistinguishable from real flags and are pulled out too; pass "--"
// to end flag parsing so everything after it stays positional.
func splitFlags(args, bools, values []string) (flagArgs, rest []string) {
	match := func(arg string, names []string) (prefix string, inline bool, ok bool) {
		for _, name := range names {
			for _, p := range []string{"--" + name, "-" + name} {
				if arg == p {
					return p, false, true
				}
				if strings.HasPrefix(arg, p+"=") {
					return p, true, true
				}
			}
		}
		return "", false, false
	}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--":
			rest = append(rest, args[i+1:]...)
			return flagArgs, rest
		case "-h", "-help", "--help":
			flagArgs = append(flagArgs, args[i])
			continue
		}
		if _, _, ok := match(args[i], bools); ok {
			flagArgs = append(flagArgs, args[i])
			continue
		}
		if _, inline, ok := match(args[i], values); ok {
			flagArgs = append(flagArgs, args[i])
			if !inline && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		rest = append(rest, args[i])
	}
	return flagArgs, rest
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
