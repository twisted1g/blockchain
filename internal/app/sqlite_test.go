package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStorePath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state #1?mode=ro.sqlite")
	if os.PathSeparator == '\\' {
		path = filepath.Join(t.TempDir(), "state #1%.sqlite")
	}
	store, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.Exec("INSERT INTO accounts (address, balance, nonce) VALUES (zeroblob(32), 42, 0)"); err != nil {
		store.close()
		t.Fatal(err)
	}
	if err := store.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database was not created at the requested path: %v", err)
	}
	reopened, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	var balance int64
	if err := reopened.db.QueryRow("SELECT balance FROM accounts").Scan(&balance); err != nil || balance != 42 {
		t.Fatalf("reopened balance = %d, error = %v; want 42", balance, err)
	}
}
