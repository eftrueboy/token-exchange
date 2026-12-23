package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// psqlShimSource is a minimal psql-compatible client backed by pgx and a real
// PostgreSQL server. It lets the unmodified migrations/run.sh execute on hosts
// without the native psql binary (for example Windows CI-less development),
// while still exercising the script's real SQL, transaction and checksum logic.
const psqlShimSource = `package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

func sqlLiteral(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

func main() {
	vars := map[string]string{}
	tuplesOnly := false
	for _, arg := range os.Args[1:] {
		switch {
		case arg == "-t" || arg == "-A" || arg == "-tA":
			tuplesOnly = true
		case arg == "-v" || arg == "-q" || arg == "-X":
			continue
		case strings.HasPrefix(arg, "-v"):
			if k, v, ok := strings.Cut(strings.TrimPrefix(arg, "-v"), "="); ok {
				vars[strings.TrimSpace(k)] = v
			}
		case strings.Contains(arg, "=") && !strings.HasPrefix(arg, "-"):
			if k, v, ok := strings.Cut(arg, "="); ok {
				vars[k] = v
			}
		}
	}

	inputBytes, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	input := string(inputBytes)
	for name, value := range vars {
		input = strings.ReplaceAll(input, ":'"+name+"'", sqlLiteral(value))
	}

	config, err := pgxpool.ParseConfig("")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	schema := os.Getenv("TX_PSQL_SCHEMA")
	if schema != "" {
		config = config.Copy()
		config.ConnConfig.RuntimeParams["search_path"] = fmt.Sprintf("%q, public", schema)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer pool.Close()

	ctx := context.Background()
	if tuplesOnly && strings.Contains(input, "SELECT") {
		rows, err := pool.Query(ctx, input)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer rows.Close()
		for rows.Next() {
			values, err := rows.Values()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			parts := make([]string, 0, len(values))
			for _, value := range values {
				if value == nil {
					parts = append(parts, "")
				} else {
					parts = append(parts, fmt.Sprint(value))
				}
			}
			fmt.Println(strings.Join(parts, "|"))
		}
		if err := rows.Err(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if _, err := pool.Exec(ctx, input); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`

func migrationRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

var (
	shimOnce     sync.Once
	shimBinDir   string
	shimBuildErr error
)

func buildPsqlShim(t *testing.T) string {
	t.Helper()
	shimOnce.Do(func() {
		binDir, err := os.MkdirTemp("", "tx-psql-shim-*")
		if err != nil {
			shimBuildErr = err
			return
		}
		fail := func(err error) {
			_ = os.RemoveAll(binDir)
			shimBuildErr = err
		}
		src := filepath.Join(binDir, "psql_main.go")
		if err := os.WriteFile(src, []byte(psqlShimSource), 0o600); err != nil {
			fail(err)
			return
		}
		name := "psql"
		if runtime.GOOS == "windows" {
			name = "psql.exe"
		}
		bin := filepath.Join(binDir, name)
		cmd := exec.Command("go", "build", "-o", bin, src)
		cmd.Dir = migrationRepoRoot(t) + "/gateway"
		if out, err := cmd.CombinedOutput(); err != nil {
			fail(fmt.Errorf("build psql shim: %w\n%s", err, out))
			return
		}
		shimBinDir = binDir
	})
	if shimBuildErr != nil {
		t.Fatal(shimBuildErr)
	}
	return shimBinDir
}

func TestMain(m *testing.M) {
	code := m.Run()
	if shimBinDir != "" {
		_ = os.RemoveAll(shimBinDir)
	}
	os.Exit(code)
}

func assertRunScriptOnErrorStop(t *testing.T) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(migrationRepoRoot(t), "migrations", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	for _, expected := range []string{
		"psql -X -v ON_ERROR_STOP=1 <<'SQL'",
		"psql -X -v ON_ERROR_STOP=1 -v version=",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("run.sh must keep %q so backend errors stop the script and fail the command", expected)
		}
	}
	if strings.Contains(text, "ON_ERROR_STOP=0") {
		t.Fatal("run.sh must not disable ON_ERROR_STOP")
	}
}

func runMigrationRunnerScript(t *testing.T, schema, migrationsDir, shimBinDir string) (string, string, error) {
	t.Helper()
	parsed, err := url.Parse(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	host, port := parsed.Hostname(), parsed.Port()
	if host == "" {
		host = "127.0.0.1"
	}
	if port == "" {
		port = "5432"
	}
	env := append(os.Environ(),
		"PATH="+shimBinDir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"TX_PSQL_SCHEMA="+schema,
		"MIGRATIONS_DIR="+migrationsDir,
		"PGHOST="+host,
		"PGPORT="+port,
		"PGDATABASE="+strings.TrimPrefix(parsed.Path, "/"),
	)
	if parsed.User != nil {
		password, _ := parsed.User.Password()
		env = append(env, "PGUSER="+parsed.User.Username(), "PGPASSWORD="+password)
	}
	if sslmode := parsed.Query().Get("sslmode"); sslmode != "" {
		env = append(env, "PGSSLMODE="+sslmode)
	}
	script := filepath.Join(migrationRepoRoot(t), "migrations", "run.sh")
	cmd := exec.Command("sh", script)
	cmd.Env = env
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func migrationChecksum(t *testing.T, path string) string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func setupMigrationRunner(t *testing.T) (*pgxpool.Pool, string, string, string) {
	t.Helper()
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skipf("sh is not available in PATH: %v", err)
	}
	assertRunScriptOnErrorStop(t)
	base, err := pgxpool.ParseConfig(os.Getenv("TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	schema := "migration_runner_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	config := base.Copy()
	config.ConnConfig.RuntimeParams["search_path"] = fmt.Sprintf(`"%s", public`, schema)
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`CREATE SCHEMA "%s"`, schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(cleanupCtx, fmt.Sprintf(`DROP SCHEMA "%s" CASCADE`, schema)); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	return pool, schema, buildPsqlShim(t), filepath.Join(migrationRepoRoot(t), "migrations")
}

func TestMigrationRunnerRealPostgresApplyAndSkip(t *testing.T) {
	pool, schema, shimBinDir, migrationsDir := setupMigrationRunner(t)
	ctx := context.Background()

	stdout, stderr, err := runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir)
	if err != nil {
		t.Fatalf("first run.sh failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	for _, version := range []string{"001_init", "002_api_keys", "003_admin_indexes", "004_usage_idempotency"} {
		if !strings.Contains(stdout, "Apply "+version) {
			t.Fatalf("stdout missing Apply %s:\n%s", version, stdout)
		}
		var checksum string
		if err := pool.QueryRow(ctx, `SELECT checksum FROM schema_migrations WHERE version=$1`, version).Scan(&checksum); err != nil {
			t.Fatal(err)
		}
		if want := migrationChecksum(t, filepath.Join(migrationsDir, version+".sql")); checksum != want {
			t.Fatalf("checksum for %s = %s, want %s", version, checksum, want)
		}
	}
	if _, err := pool.Exec(ctx, readMigrationFile(t, "preflight/004_usage_idempotency_preflight.sql")); err != nil {
		t.Fatalf("post-migration preflight: %v", err)
	}

	stdout, stderr, err = runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir)
	if err != nil {
		t.Fatalf("repeat run.sh failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	for _, version := range []string{"001_init", "002_api_keys", "003_admin_indexes", "004_usage_idempotency"} {
		if !strings.Contains(stdout, "Skip "+version+" (already applied)") {
			t.Fatalf("stdout missing Skip %s:\n%s", version, stdout)
		}
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("schema_migrations count = %d, want 4", count)
	}
}

func TestMigrationRunnerRealPostgresChecksumMismatch(t *testing.T) {
	pool, schema, shimBinDir, migrationsDir := setupMigrationRunner(t)
	ctx := context.Background()
	if stdout, stderr, err := runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir); err != nil {
		t.Fatalf("initial run.sh failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}

	if _, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum=$1 WHERE version='003_admin_indexes'`,
		strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir)
	if err == nil {
		t.Fatalf("run.sh unexpectedly succeeded on checksum mismatch:\n%s", stdout)
	}
	if !strings.Contains(stderr, "Migration checksum mismatch: 003_admin_indexes") {
		t.Fatalf("stderr = %q, want checksum mismatch message", stderr)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("schema_migrations count = %d, want 4", count)
	}
}

func copyMigrationsDir(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		body, err := os.ReadFile(filepath.Join(src, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, entry.Name()), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func TestMigrationRunnerRealPostgresRollbackOnDuplicateData(t *testing.T) {
	pool, schema, shimBinDir, migrationsDir := setupMigrationRunner(t)
	ctx := context.Background()
	copyDir := copyMigrationsDir(t, migrationsDir)

	// Apply 001~003 only, then insert duplicate usage facts before 004 runs.
	cleanDir := t.TempDir()
	for _, name := range []string{"001_init.sql", "002_api_keys.sql", "003_admin_indexes.sql"} {
		body, err := os.ReadFile(filepath.Join(copyDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cleanDir, name), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if stdout, stderr, err := runMigrationRunnerScript(t, schema, cleanDir, shimBinDir); err != nil {
		t.Fatalf("bootstrap 001~003 failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO usage_events(event_id, event_type, tenant_id, user_id, api_key_id,
		request_id, attempt_id, resource_id, usage_details, usage_source, status)
		VALUES
		(gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
		 '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222',
		 'model', '{}', 'unknown', 'success'),
		(gen_random_uuid(), 'llm_call', 'tenant', 'user', 'key',
		 '11111111-1111-4111-8111-111111111111', '22222222-2222-4222-8222-222222222222',
		 'model', '{}', 'unknown', 'success')`); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := runMigrationRunnerScript(t, schema, copyDir, shimBinDir)
	if err == nil {
		t.Fatalf("run.sh unexpectedly succeeded with duplicate usage facts:\n%s", stdout)
	}
	if !strings.Contains(stderr, "could not create unique index") {
		t.Fatalf("stderr = %q, want unique index creation failure", stderr)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("schema_migrations count = %d, want 3 (004 must roll back)", count)
	}
	var idxExists bool
	if err := pool.QueryRow(ctx,
		`SELECT to_regclass(format('%I.%I', $1::text,'uq_usage_events_request_attempt_type')) IS NOT NULL`,
		schema).Scan(&idxExists); err != nil {
		t.Fatal(err)
	}
	if idxExists {
		t.Fatal("004 unique index must not exist after rollback")
	}
	var duplicated int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM usage_events WHERE request_id='11111111-1111-4111-8111-111111111111'
		 AND attempt_id='22222222-2222-4222-8222-222222222222' AND event_type='llm_call'`).Scan(&duplicated); err != nil {
		t.Fatal(err)
	}
	if duplicated != 2 {
		t.Fatalf("duplicate usage_events count = %d, want 2 (must remain untouched)", duplicated)
	}
}

func TestMigrationRunnerRealPostgresRollbackOnFailingStatement(t *testing.T) {
	pool, schema, shimBinDir, migrationsDir := setupMigrationRunner(t)
	ctx := context.Background()
	copyDir := copyMigrationsDir(t, migrationsDir)
	probe := `CREATE TABLE probe_rollback (id INT);
INSERT INTO nonexistent_table_for_rollback_probe (id) VALUES (1);
`
	if err := os.WriteFile(filepath.Join(copyDir, "005_zz_failure_probe.sql"), []byte(probe), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, err := runMigrationRunnerScript(t, schema, copyDir, shimBinDir)
	if err == nil {
		t.Fatalf("run.sh unexpectedly succeeded on failing statement:\n%s", stdout)
	}
	if !strings.Contains(stderr, "nonexistent_table_for_rollback_probe") {
		t.Fatalf("stderr = %q, want failing statement error", stderr)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass(format('%I.%I', $1::text,'probe_rollback')) IS NOT NULL`,
		schema).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if exists {
		t.Fatal("probe_rollback must not exist after transaction rollback")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("schema_migrations count = %d, want 4 (001~004 applied, 005 rolled back)", count)
	}
}

func TestMigrationRunnerRealPostgresLegacyBackslashChecksum(t *testing.T) {
	pool, schema, shimBinDir, migrationsDir := setupMigrationRunner(t)
	ctx := context.Background()
	if stdout, stderr, err := runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir); err != nil {
		t.Fatalf("initial run.sh failed: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	legacy := `\` + migrationChecksum(t, filepath.Join(migrationsDir, "002_api_keys.sql"))
	if _, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum=$1 WHERE version='002_api_keys'`, legacy); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir)
	if err != nil {
		t.Fatalf("legacy backslash checksum should be accepted: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "Skip 002_api_keys (already applied)") {
		t.Fatalf("stdout missing Skip 002_api_keys:\n%s", stdout)
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT checksum FROM schema_migrations WHERE version='002_api_keys'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != legacy {
		t.Fatalf("legacy checksum was rewritten to %q; expected read-only comparison", stored)
	}

	wrongLegacy := `\` + strings.Repeat("f", 64)
	if _, err := pool.Exec(ctx, `UPDATE schema_migrations SET checksum=$1 WHERE version='002_api_keys'`, wrongLegacy); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err = runMigrationRunnerScript(t, schema, migrationsDir, shimBinDir)
	if err == nil {
		t.Fatalf("run.sh unexpectedly accepted legacy checksum with wrong hash:\n%s", stdout)
	}
	if !strings.Contains(stderr, "Migration checksum mismatch: 002_api_keys") {
		t.Fatalf("stderr = %q, want checksum mismatch message", stderr)
	}
}
