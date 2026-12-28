// Command serverversion prints SELECT version() of the live-test server. It
// needs nothing but the driver, so it is also the program that
// scripts/consumer_test.sh builds outside this module.
package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"time"

	_ "github.com/cubrid-lab/cubrid-go"
)

func main() {
	version, err := serverVersion()
	if err != nil {
		fmt.Fprintln(os.Stderr, "serverversion:", err)
		os.Exit(1)
	}
	fmt.Println(version)
}

func serverVersion() (string, error) {
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = "cubrid://dba:@localhost:33000/testdb"
	}
	db, err := sql.Open("cubrid", dsn)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var version string
	err = db.QueryRowContext(ctx, "SELECT version()").Scan(&version)
	return version, err
}
