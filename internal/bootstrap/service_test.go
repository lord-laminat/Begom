package bootstrap

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/rychkin/Begom/internal/config"
)

func TestStandaloneProfileHasNoAgentIdentities(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profile")
	if err := initWithWorkers(dir, "kinescope", true, 0); err != nil {
		t.Fatal(err)
	}
	var c config.Coordinator
	if err := config.Read(filepath.Join(dir, "config/coordinator.json"), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Workers) != 0 || c.Source.Mock || c.Source.ID != "kinescope" {
		t.Fatal("standalone must start empty with Kinescope")
	}
	for _, name := range []string{"worker-1.crt", "worker-1.key", "worker-1-role-id"} {
		if _, err := os.Stat(filepath.Join(dir, "secrets", name)); !os.IsNotExist(err) {
			t.Fatal("unexpected agent bootstrap identity", name, err)
		}
	}
	if err := initWithWorkers(dir, "kinescope", true, 0); err == nil {
		t.Fatal("existing profile must preserve its identities")
	}
}

func TestPermissionsPreservesProvisionedWorkerOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires mapped root with chown capability")
	}
	dir := filepath.Join(t.TempDir(), "profile")
	if err := initWithWorkers(dir, "kinescope", true, 0); err != nil {
		t.Fatal(err)
	}
	stage := filepath.Join(dir, "storage/staging/worker-1")
	if err := os.MkdirAll(stage, 0770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(stage, 11000, 10000); err != nil {
		t.Fatal(err)
	}
	if err := Permissions(dir); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(stage)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Sys().(*syscall.Stat_t).Uid != 11000 {
		t.Fatal("initializer replaced dynamic worker UID")
	}
}
