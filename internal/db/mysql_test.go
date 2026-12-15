package db

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	mysqlDriver "github.com/go-sql-driver/mysql"
)

func TestMySQLQueryRowsAffected(t *testing.T) {
	state := &fakeSQLState{
		exec: func(context.Context, string) (driver.Result, error) {
			return driver.RowsAffected(7), nil
		},
	}
	result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "/* leading */ UPDATE items SET enabled = 0", 0, time.Second)
	if err != nil {
		t.Fatalf("query returned error: %v", err)
	}
	if result.RowsAffected != 7 || result.Error != nil {
		t.Fatalf("unexpected result: %+v", result)
	}
	if len(result.Columns) != 0 || len(result.Rows) != 0 {
		t.Fatalf("exec returned row data: %+v", result)
	}
	if len(state.execs) != 1 || len(state.queries) != 0 {
		t.Fatalf("wrong database/sql path: exec=%v query=%v", state.execs, state.queries)
	}
}

func TestMySQLQueryEmptyRowsKeepsColumns(t *testing.T) {
	rows := newFakeRows([]string{"id", "name"}, []string{"INT", "VARCHAR"}, nil)
	state := &fakeSQLState{query: func(context.Context, string) (driver.Rows, error) { return rows, nil }}
	result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "SELECT id, name FROM items WHERE 0", 0, time.Second)
	if err != nil {
		t.Fatalf("query returned error: %v", err)
	}
	if !reflect.DeepEqual(result.Columns, []string{"id", "name"}) || len(result.Rows) != 0 || result.Truncated {
		t.Fatalf("unexpected result: %+v", result)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	if !strings.Contains(string(encoded), `"rows":[]`) || !strings.Contains(string(encoded), `"error":null`) {
		t.Fatalf("wrong DTO arrays/null: %s", encoded)
	}
}

func TestMySQLQueryLimitAndTruncation(t *testing.T) {
	for _, test := range []struct {
		name          string
		limit         uint64
		total         int
		wantRows      int
		wantTruncated bool
		wantDelivered int
	}{
		{name: "caller limit", limit: 2, total: 4, wantRows: 2, wantTruncated: true, wantDelivered: 3},
		{name: "five thousand cap", limit: 9000, total: MaxRows + 1, wantRows: MaxRows, wantTruncated: true, wantDelivered: MaxRows + 1},
		{name: "exact cap is not truncated", limit: 0, total: MaxRows, wantRows: MaxRows, wantTruncated: false, wantDelivered: MaxRows},
	} {
		t.Run(test.name, func(t *testing.T) {
			rows := &fakeRows{
				columns:   []string{"id"},
				typeNames: []string{"INT"},
				total:     test.total,
				values: func(index int) []driver.Value {
					return []driver.Value{[]byte("1")}
				},
			}
			state := &fakeSQLState{query: func(context.Context, string) (driver.Rows, error) { return rows, nil }}
			result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "SELECT id FROM generated", test.limit, time.Second)
			if err != nil {
				t.Fatalf("query returned error: %v", err)
			}
			if len(result.Rows) != test.wantRows || result.Truncated != test.wantTruncated || rows.delivered != test.wantDelivered || !rows.closed {
				t.Fatalf("rows=%d truncated=%v delivered=%d closed=%v", len(result.Rows), result.Truncated, rows.delivered, rows.closed)
			}
		})
	}
}

func TestMySQLQueryTimeoutShape(t *testing.T) {
	state := &fakeSQLState{query: func(ctx context.Context, _ string) (driver.Rows, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	_, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "SELECT SLEEP(10)", 0, 20*time.Millisecond)
	var ipcErr *ipc.Error
	if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeTimeout || !strings.Contains(ipcErr.Message, "SQL execution timed out") {
		t.Fatalf("wrong timeout error: %#v", err)
	}
}

func TestMySQLQueryServerErrorStaysInDTO(t *testing.T) {
	state := &fakeSQLState{query: func(context.Context, string) (driver.Rows, error) {
		return nil, errors.New("ERROR 1064 syntax")
	}}
	result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "SELECT broken", 0, time.Second)
	if err != nil || result.Error == nil || *result.Error != "ERROR 1064 syntax" {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestMySQLQueryTransportErrorsAreDisconnected(t *testing.T) {
	for _, test := range []struct {
		name      string
		statement string
		err       error
	}{
		{name: "bad connection", statement: "UPDATE items SET enabled = 0", err: driver.ErrBadConn},
		{name: "driver invalid connection", statement: "SELECT 1", err: mysqlDriver.ErrInvalidConn},
		{name: "connection reset", statement: "UPDATE items SET enabled = 0", err: &net.OpError{Op: "write", Net: "tcp", Err: errors.New("connection reset by peer")}},
		{name: "EOF", statement: "SELECT 1", err: io.EOF},
		{name: "unexpected EOF", statement: "UPDATE items SET enabled = 0", err: io.ErrUnexpectedEOF},
		{name: "short write", statement: "UPDATE items SET enabled = 0", err: io.ErrShortWrite},
		{name: "closed network connection", statement: "SELECT 1", err: net.ErrClosed},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := &fakeSQLState{
				query: func(context.Context, string) (driver.Rows, error) { return nil, test.err },
				exec:  func(context.Context, string) (driver.Result, error) { return nil, test.err },
			}
			result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), test.statement, 0, time.Second)
			var ipcErr *ipc.Error
			if !errors.As(err, &ipcErr) || ipcErr.Code != ipc.CodeDisconnected {
				t.Fatalf("result=%+v err=%#v", result, err)
			}
			if result.Error != nil || !errors.Is(err, test.err) {
				t.Fatalf("result=%+v err=%#v", result, err)
			}
		})
	}
}

func TestMySQLDriverServerErrorsStayInDTO(t *testing.T) {
	for _, test := range []struct {
		name      string
		statement string
		err       *mysqlDriver.MySQLError
	}{
		{name: "syntax", statement: "SELECT broken", err: &mysqlDriver.MySQLError{Number: 1064, Message: `syntax error near "EOF"`}},
		{name: "relation", statement: "SELECT * FROM missing", err: &mysqlDriver.MySQLError{Number: 1146, Message: "Table 'network error.missing' doesn't exist"}},
		{name: "column", statement: "SELECT missing", err: &mysqlDriver.MySQLError{Number: 1054, Message: "Unknown column 'driver: bad connection'"}},
		{name: "constraint", statement: "INSERT INTO items VALUES (1)", err: &mysqlDriver.MySQLError{Number: 1062, Message: "Duplicate entry '1' for key 'PRIMARY'"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := &fakeSQLState{
				query: func(context.Context, string) (driver.Rows, error) { return nil, test.err },
				exec:  func(context.Context, string) (driver.Result, error) { return nil, test.err },
			}
			result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), test.statement, 0, time.Second)
			if err != nil || result.Error == nil || *result.Error != test.err.Error() {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestMySQLJSONValuesAreLossless(t *testing.T) {
	columns := []string{"safe", "min", "umax", "decimal", "null", "binary", "text", "double", "invalid", "json"}
	types := []string{"INT", "BIGINT", "UNSIGNED BIGINT", "DECIMAL", "INT", "VARBINARY", "VARCHAR", "DOUBLE", "VARCHAR", "JSON"}
	values := [][]driver.Value{{
		[]byte("42"),
		[]byte("-9223372036854775808"),
		[]byte("18446744073709551615"),
		[]byte("1234567890.012300"),
		nil,
		[]byte{0, 255, 1},
		[]byte("hello"),
		[]byte("1.25"),
		[]byte{255},
		[]byte(`{"a":1}`),
	}}
	rows := newFakeRows(columns, types, values)
	state := &fakeSQLState{query: func(context.Context, string) (driver.Rows, error) { return rows, nil }}
	result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "SELECT values", 0, time.Second)
	if err != nil {
		t.Fatalf("query returned error: %v", err)
	}
	want := []any{int64(42), "-9223372036854775808", "18446744073709551615", "1234567890.012300", nil, "AP8B", "hello", 1.25, "/w==", `{"a":1}`}
	if !reflect.DeepEqual(result.Rows[0], want) {
		t.Fatalf("got  %#v\nwant %#v", result.Rows[0], want)
	}
	if _, err := json.Marshal(result); err != nil {
		t.Fatalf("marshal values: %v", err)
	}
}

func TestStatementReturnsRowsSkipsComments(t *testing.T) {
	for statement, want := range map[string]bool{
		" SELECT 1":                                          true,
		"/* hint */ SHOW DATABASES":                          true,
		"/* hint */ (SELECT 1 UNION SELECT 2);":              true,
		"(SELECT 1);":                                        true,
		"(TABLE items)":                                      true,
		"(VALUES ROW(1))":                                    true,
		"-- note\n UPDATE t SET x=1":                         false,
		"# note\nDELETE FROM t":                              false,
		"WITH x AS (SELECT 1) SELECT * FROM x":               true,
		"WITH x AS (SELECT 1) UPDATE items SET enabled = 0":  false,
		"WITH RECURSIVE x AS (SELECT 1) DELETE FROM items":   false,
		"WITH x AS (SELECT ')') SELECT * FROM x":             true,
		"WITH x AS (SELECT 1) INSERT INTO t SELECT * FROM x": false,
		"INSERT INTO t VALUES (1)":                           false,
		// MariaDB RETURNING clauses return rows.
		"INSERT INTO t VALUES (1) RETURNING id":                 true,
		"DELETE FROM t WHERE id = 1 RETURNING *;":               true,
		"REPLACE INTO t VALUES (1) returning id":                true,
		"INSERT INTO t VALUES ('returning')":                    false,
		"INSERT INTO t VALUES (\"x\\\" RETURNING\")":            false,
		"INSERT INTO `returning` VALUES (1)":                    false,
		"UPDATE t SET note = 'it''s returning' WHERE id = 1":    false,
		"UPDATE t SET my_returning = 1":                         false,
		"DELETE FROM t /* RETURNING id */":                      false,
		"DELETE FROM t -- RETURNING id\n":                       false,
		"DELETE FROM t # RETURNING id\n":                        false,
		"DELETE FROM t; SELECT 1 RETURNING":                     false,
		"INSERT INTO t SELECT * FROM (SELECT 1 AS returning) s": false,
		"/* a /* b */ SELECT 1":                                 true,
		"--1\nSELECT 1":                                         false,
	} {
		if got := statementReturnsRows(statement, sqlDialectMySQL); got != want {
			t.Errorf("statementReturnsRows(%q)=%v want %v", statement, got, want)
		}
	}
}

func TestMySQLReturningUsesRowsPath(t *testing.T) {
	rows := newFakeRows([]string{"id"}, []string{"INT"}, [][]driver.Value{{[]byte("5")}})
	state := &fakeSQLState{query: func(context.Context, string) (driver.Rows, error) { return rows, nil }}
	result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "INSERT INTO items (name) VALUES ('a') RETURNING id", 0, time.Second)
	if err != nil || result.Error != nil {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(state.queries) != 1 || len(state.execs) != 0 || len(result.Rows) != 1 || result.Rows[0][0] != int64(5) {
		t.Fatalf("result=%+v queries=%v execs=%v", result, state.queries, state.execs)
	}
}

func TestMySQLParenthesizedQueryUsesRowsPath(t *testing.T) {
	rows := newFakeRows([]string{"value"}, []string{"INT"}, [][]driver.Value{{[]byte("1")}})
	state := &fakeSQLState{query: func(context.Context, string) (driver.Rows, error) { return rows, nil }}
	result, err := queryMySQL(context.Background(), newFakeSQLDB(t, state), "(SELECT 1);", 0, time.Second)
	if err != nil || result.Error != nil {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if len(state.queries) != 1 || len(state.execs) != 0 || len(result.Rows) != 1 || result.Rows[0][0] != int64(1) {
		t.Fatalf("result=%+v queries=%v execs=%v", result, state.queries, state.execs)
	}
}

func TestMySQLBITValuesUseBigEndianBytes(t *testing.T) {
	for _, test := range []struct {
		name  string
		value []byte
		want  any
	}{
		{name: "zero BIT1", value: []byte{0}, want: uint64(0)},
		{name: "one BIT1", value: []byte{1}, want: uint64(1)},
		{name: "ASCII digit is numeric byte", value: []byte("1"), want: uint64(49)},
		{name: "ASCII nine is numeric byte", value: []byte("9"), want: uint64(57)},
		{name: "multiple bytes are big endian", value: []byte{0x31, 0x32}, want: uint64(12594)},
		{name: "above JavaScript safe integer", value: []byte{0x00, 0x20, 0, 0, 0, 0, 0, 0}, want: "9007199254740992"},
		{name: "wide BIT64", value: []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, want: "18446744073709551615"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := mysqlBytesValue(test.value, "BIT"); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("mysqlBytesValue(%x)=%#v want %#v", test.value, got, test.want)
			}
		})
	}
}

func TestMySQLDescribeFunctionalIndexNullableColumn(t *testing.T) {
	state := &fakeSQLState{query: func(_ context.Context, statement string) (driver.Rows, error) {
		switch {
		case strings.Contains(statement, "information_schema.columns"):
			return newFakeRows(
				[]string{"column_name", "data_type", "is_nullable", "column_key", "column_default", "extra"},
				nil,
				[][]driver.Value{{"id", "int", "NO", "PRI", nil, ""}},
			), nil
		case strings.Contains(statement, "information_schema.statistics"):
			return newFakeRows(
				[]string{"index_name", "non_unique", "seq_in_index", "column_name"},
				nil,
				[][]driver.Value{{"PRIMARY", int64(0), int64(1), "id"}, {"idx_lower", int64(1), int64(1), nil}},
			), nil
		default:
			return nil, errors.New("unexpected metadata query")
		}
	}}
	service := NewService(nil)
	service.conns["mysql"] = &mysqlConnection{db: newFakeSQLDB(t, state), database: "app"}
	description, err := service.Describe(context.Background(), "mysql", "", "items")
	if err != nil {
		t.Fatalf("describe: %v", err)
	}
	if len(description.Indexes) != 2 || description.Indexes[0].Column != "id" || description.Indexes[1].Name != "idx_lower" || description.Indexes[1].Column != "" {
		t.Fatalf("description=%+v", description)
	}
	encoded, err := json.Marshal(description.Indexes[1])
	if err != nil || !strings.Contains(string(encoded), `"column":""`) {
		t.Fatalf("functional index DTO=%s err=%v", encoded, err)
	}
}
