package db

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/Hello-CTF/NexTerm/internal/ipc"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

type postgresConnection struct {
	db *sql.DB
}

func (c *postgresConnection) Close() error {
	return c.db.Close()
}

func connectPostgres(ctx context.Context, config PostgresConfig) (*postgresConnection, error) {
	if config.Port == 0 {
		config.Port = 5432
	}
	dsn := &url.URL{
		Scheme: "postgres",
		Host:   net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port))),
		Path:   "/" + config.Database,
	}
	if config.Username != "" || config.Password != "" {
		dsn.User = url.UserPassword(config.Username, config.Password)
	}
	query := dsn.Query()
	query.Set("sslmode", "disable")
	dsn.RawQuery = query.Encode()

	parsed, err := pgx.ParseConfig(dsn.String())
	if err != nil {
		return nil, badParam(msg.Errorf("PostgreSQL configuration is invalid: %w", err))
	}
	parsed.Password = config.Password
	if config.Database == "" {
		parsed.Database = parsed.User
	}
	if config.TLSConfig != nil {
		parsed.TLSConfig = config.TLSConfig.Clone()
	}
	parsed.Fallbacks = nil
	parsed.ConnectTimeout = 10 * time.Second
	parsed.RuntimeParams = map[string]string{}
	if config.DialContext != nil {
		// Preserve the original remote hostname for SSH and TLS instead of resolving it locally.
		parsed.LookupFunc = func(_ context.Context, host string) ([]string, error) {
			return []string{host}, nil
		}
		parsed.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			return config.DialContext(ctx, network, address)
		}
	}

	database := sql.OpenDB(stdlib.GetConnector(*parsed))
	database.SetMaxOpenConns(4)
	database.SetMaxIdleConns(4)
	database.SetConnMaxIdleTime(5 * time.Minute)
	database.SetConnMaxLifetime(time.Hour)

	pingContext, cancel := context.WithTimeout(ctx, 10*time.Second)
	err = database.PingContext(pingContext)
	cancel()
	if err != nil {
		_ = database.Close()
		if config.DialContext != nil {
			var ipcErr *ipc.Error
			if errors.As(err, &ipcErr) {
				return nil, ipcErr
			}
		}
		return nil, internalError(msg.T("PostgreSQL connection failed"), err)
	}
	return &postgresConnection{db: database}, nil
}

func postgresSchemas(ctx context.Context, connection *postgresConnection) ([]string, error) {
	schemas, err := queryStrings(ctx, connection.db, "SELECT schema_name FROM information_schema.schemata ORDER BY schema_name")
	if err != nil {
		return nil, internalError(msg.T("Read PostgreSQL schema list"), err)
	}
	return schemas, nil
}

func postgresTables(ctx context.Context, connection *postgresConnection, schema string) ([]string, error) {
	schema, err := postgresSchema(ctx, connection, schema)
	if err != nil {
		return nil, err
	}
	tables, err := queryStrings(ctx, connection.db, "SELECT table_name FROM information_schema.tables WHERE table_schema = $1 ORDER BY table_name", schema)
	if err != nil {
		return nil, internalError(msg.T("Read PostgreSQL table list"), err)
	}
	return tables, nil
}

func postgresDescribe(ctx context.Context, connection *postgresConnection, schema, table string) (TableDescribe, error) {
	schema, err := postgresSchema(ctx, connection, schema)
	if err != nil {
		return TableDescribe{}, err
	}
	if table == "" {
		return TableDescribe{}, badParam(msg.New("The table name cannot be empty"))
	}

	primaryKeys, err := queryStrings(ctx, connection.db, `SELECT a.attname
		FROM pg_constraint c
		JOIN pg_class t ON t.oid = c.conrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = ANY(c.conkey)
		WHERE c.contype = 'p' AND n.nspname = $1 AND t.relname = $2`, schema, table)
	if err != nil {
		return TableDescribe{}, internalError(msg.T("Read PostgreSQL primary keys"), err)
	}
	primaryKeySet := make(map[string]struct{}, len(primaryKeys))
	for _, name := range primaryKeys {
		primaryKeySet[name] = struct{}{}
	}

	description := TableDescribe{Columns: []TableColumn{}, Indexes: []TableIndex{}}
	columns, err := connection.db.QueryContext(ctx, `SELECT column_name, data_type, is_nullable, column_default, is_identity
		FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 ORDER BY ordinal_position`, schema, table)
	if err != nil {
		return TableDescribe{}, internalError(msg.T("Read PostgreSQL column list"), err)
	}
	for columns.Next() {
		var column TableColumn
		var nullable string
		var defaultValue sql.NullString
		var identity string
		if err := columns.Scan(&column.Name, &column.Type, &nullable, &defaultValue, &identity); err != nil {
			_ = columns.Close()
			return TableDescribe{}, internalError(msg.T("Read PostgreSQL column list"), err)
		}
		column.Nullable = nullable == "YES"
		if defaultValue.Valid {
			value := defaultValue.String
			column.Default = &value
		}
		if identity == "YES" {
			column.Extra = "identity"
		}
		if _, ok := primaryKeySet[column.Name]; ok {
			column.Key = "PRI"
		}
		description.Columns = append(description.Columns, column)
	}
	if err := errors.Join(columns.Err(), columns.Close()); err != nil {
		return TableDescribe{}, internalError(msg.T("Read PostgreSQL column list"), err)
	}

	indexes, err := connection.db.QueryContext(ctx, `SELECT ic.relname, i.indisunique, k.ord, COALESCE(a.attname, '')
		FROM pg_index i
		JOIN pg_class ic ON ic.oid = i.indexrelid
		JOIN pg_class t ON t.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = t.relnamespace
		CROSS JOIN LATERAL unnest(i.indkey::int2[]) WITH ORDINALITY AS k(attnum, ord)
		LEFT JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
		WHERE n.nspname = $1 AND t.relname = $2
		ORDER BY ic.relname, k.ord`, schema, table)
	if err != nil {
		return TableDescribe{}, internalError(msg.T("Read PostgreSQL index list"), err)
	}
	for indexes.Next() {
		var index TableIndex
		if err := indexes.Scan(&index.Name, &index.Unique, &index.Seq, &index.Column); err != nil {
			_ = indexes.Close()
			return TableDescribe{}, internalError(msg.T("Read PostgreSQL index list"), err)
		}
		description.Indexes = append(description.Indexes, index)
	}
	if err := errors.Join(indexes.Err(), indexes.Close()); err != nil {
		return TableDescribe{}, internalError(msg.T("Read PostgreSQL index list"), err)
	}
	return description, nil
}

func queryPostgres(ctx context.Context, database *sql.DB, statement string, limit uint64, timeout time.Duration) (QueryResult, error) {
	return querySQL(ctx, database, statement, sqlDialectPostgres, limit, timeout, postgresJSONValue)
}

func postgresSchema(ctx context.Context, connection *postgresConnection, schema string) (string, error) {
	if schema != "" {
		return schema, nil
	}
	var current sql.NullString
	if err := connection.db.QueryRowContext(ctx, "SELECT current_schema()").Scan(&current); err != nil {
		return "", internalError(msg.T("Read the current PostgreSQL schema"), err)
	}
	if !current.Valid || current.String == "" {
		return "", badParam(msg.New("Select a schema"))
	}
	return current.String, nil
}
