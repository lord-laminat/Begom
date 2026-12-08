package db

import (
	"strconv"
	"strings"
	"testing"
)

func TestRestoreSupportsLatestMigration(t *testing.T) {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	latest := 0
	for _, entry := range entries {
		version, err := strconv.Atoi(strings.Split(entry.Name(), "_")[0])
		if err != nil {
			t.Fatal(err)
		}
		latest = max(latest, version)
	}
	if latest != SchemaVersion {
		t.Fatalf("backup restore supports schema %d, migrations create schema %d", SchemaVersion, latest)
	}
}
