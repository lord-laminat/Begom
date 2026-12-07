package bootstrap

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/rychkin/Begom/internal/config"
	"github.com/rychkin/Begom/internal/model"
)

// PrepareService publishes a complete profile atomically before consumers start.
func PrepareService(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(filepath.Dir(dir), ".prepare.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if _, err = os.Stat(filepath.Join(dir, "client.json")); os.IsNotExist(err) {
		temporary, err := os.MkdirTemp(filepath.Dir(dir), ".prepare-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temporary)
		if err = initWithWorkers(temporary, "kinescope", true, 0); err != nil {
			return err
		}
		entries, err := os.ReadDir(filepath.Join(temporary, "config"))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := filepath.Join(temporary, "config", entry.Name())
			raw, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			raw = []byte(strings.ReplaceAll(string(raw), "/run/secrets/", dir+"/secrets/"))
			if err = os.WriteFile(name, raw, 0644); err != nil {
				return err
			}
		}
		var c config.Coordinator
		if err = config.Read(filepath.Join(temporary, "config/coordinator.json"), &c); err != nil {
			return err
		}
		c.Storage.Root, c.Storage.MountPath, c.Storage.Mode = dir+"/storage", "/state", "local"
		c.Bao.RoleIDFile, c.Bao.SecretIDFile = dir+"/secrets/coordinator-role-id", dir+"/secrets/coordinator-secret-id"
		c.NodePackageDir = dir + "/packages"
		if err = c.Validate(); err != nil {
			return err
		}
		raw, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(temporary, "config/coordinator.json"), raw, 0644); err != nil {
			return err
		}
		clientJSON, err := json.MarshalIndent(config.Client{
			URL: c.PublicOrigin, CA: dir + "/secrets/ca.crt", Username: "admin", PasswordFile: dir + "/client-password",
		}, "", "  ")
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(temporary, "client.json"), clientJSON, 0600); err != nil {
			return err
		}
		// The SQL connection string is stored separately from the JSON profile.
		for _, name := range []string{"database-url", "backup-db-url", "metrics-db-url", "restore-db-url"} {
			file := filepath.Join(temporary, "secrets", name)
			raw, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			if err = os.WriteFile(file, []byte(strings.ReplaceAll(string(raw), "/run/secrets/", dir+"/secrets/")), 0600); err != nil {
				return err
			}
		}
		if err = os.WriteFile(filepath.Join(temporary, "secrets/provisioner-token"), []byte(model.NewID()+model.NewID()), 0600); err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(temporary, "nfs-clients.conf"), nil, 0644); err != nil {
			return err
		}
		for _, suffix := range []string{"role-id", "secret-id"} {
			if err = os.WriteFile(filepath.Join(temporary, "secrets", "provisioner-"+suffix), nil, 0600); err != nil {
				return err
			}
		}
		if err = os.Chmod(temporary, 0755); err != nil {
			return err
		}
		if err = os.Rename(temporary, dir); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	packageManifest := filepath.Join(dir, "packages", model.Version+".json")
	if _, err = os.Stat(packageManifest); os.IsNotExist(err) {
		temporary, err := os.MkdirTemp(filepath.Join(dir, "packages"), ".package-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(temporary)
		if err = Package("/usr/local/bin/agent", filepath.Join(dir, "bootstrap/package.key"), temporary, model.Version); err != nil {
			return err
		}
		for _, suffix := range []string{".tgz", ".json"} {
			if err = os.Rename(filepath.Join(temporary, model.Version+suffix), filepath.Join(dir, "packages", model.Version+suffix)); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	if err = Permissions(dir); err != nil {
		return err
	}
	if err = os.Chmod(filepath.Join(dir, "config"), 0755); err != nil {
		return err
	}
	if err = os.Chmod(filepath.Join(dir, "bootstrap"), 0700); err != nil {
		return err
	}
	var configured config.Coordinator
	if err = config.Read(filepath.Join(dir, "config/coordinator.json"), &configured); err != nil {
		return err
	}
	fmt.Println("Begom: " + configured.PublicOrigin + ". Login: admin. Password: docker compose exec provisioner cat /state/profile/client-password")
	return nil
}
