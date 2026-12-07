package bootstrap

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rychkin/Begom/internal/config"
	"github.com/rychkin/Begom/internal/pki"
	"github.com/rychkin/Begom/internal/wire"
	"golang.org/x/crypto/ssh"
)

// ProvisionIdentity creates an isolated AppRole using bootstrap authority. Only the
// internal provisioning service has access to this recovery material.
func ProvisionIdentity(ctx context.Context, dir, id, bundle string) error {

	tc, err := wire.TLS(config.TLS{CA: filepath.Join(dir, "secrets/ca.crt")}, false)
	if err != nil {
		return err
	}
	api := &baoAPI{url: "https://openbao:8200", http: &http.Client{Transport: &http.Transport{TLSClientConfig: tc}, Timeout: 10 * time.Second}}
	roleID, err := config.Secret(filepath.Join(dir, "secrets/provisioner-role-id"))
	if err != nil {
		return err
	}
	secretID, err := config.Secret(filepath.Join(dir, "secrets/provisioner-secret-id"))
	if err != nil {
		return err
	}
	var login struct {
		Auth struct {
			Token string `json:"client_token"`
		} `json:"auth"`
	}
	if err = api.call(ctx, "POST", "/v1/auth/approle/login", map[string]string{"role_id": roleID, "secret_id": secretID}, &login); err != nil {
		return err
	}
	api.token = login.Auth.Token
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	cert, err := read("secrets/ca.crt")
	if err != nil {
		return err
	}
	key, err := read("bootstrap/ca.key")
	if err != nil {
		return err
	}
	ca, err := pki.Parse(cert, key)
	if err != nil {
		return err
	}
	leaf, private, err := ca.Issue(id, "spiffe://begom/worker/"+id, []string{id, "localhost", "127.0.0.1"}, true)
	if err != nil {
		return err
	}
	secretsDir := filepath.Join(bundle, "secrets")
	if err = os.MkdirAll(secretsDir, 0700); err != nil {
		return err
	}
	putFile := func(name string, b []byte) error { return os.WriteFile(filepath.Join(secretsDir, name), b, 0600) }
	if err = putFile("ca.crt", cert); err != nil {
		return err
	}
	if err = putFile(id+".crt", leaf); err != nil {
		return err
	}
	if err = putFile(id+".key", private); err != nil {
		return err
	}
	if err = api.put(ctx, "begom/agents/"+id+"/tls", map[string]string{"cert": string(leaf), "key": string(private)}); err != nil {
		return err
	}
	for _, kind := range []string{"ssh", "terminal"} {

		loadPair := func(prefix string, host bool) ([]byte, []byte, error) {
			privatePath := filepath.Join(secretsDir, prefix+".key")
			publicPath := filepath.Join(secretsDir, prefix+".pub")
			if private, err := os.ReadFile(privatePath); err == nil {
				signer, err := ssh.ParsePrivateKey(private)
				if err != nil {
					return nil, nil, err
				}
				public := ssh.MarshalAuthorizedKey(signer.PublicKey())
				err = atomicIdentityFile(publicPath, public)
				return private, public, err
			} else if !os.IsNotExist(err) {
				return nil, nil, err
			}
			private, public, err := pki.SSH()
			if err != nil {
				return nil, nil, err
			}
			if host {
				private, err = pki.OpenSSHPrivate(private)
				if err != nil {
					return nil, nil, err
				}
			}
			if err = atomicIdentityFile(privatePath, private); err != nil {
				return nil, nil, err
			}
			if err = atomicIdentityFile(publicPath, public); err != nil {
				return nil, nil, err
			}
			return private, public, nil
		}
		_, _, err := loadPair(id+"-"+kind+"-host", true)
		if err != nil {
			return err
		}
		client, _, err := loadPair(id+"-"+kind+"-client", false)
		if err != nil {
			return err
		}

		if err = api.put(ctx, "begom/coordinator/"+kind+"/"+id, map[string]string{"private_key": string(client)}); err != nil {
			return err
		}
	}
	pub, err := read("secrets/package.pub")
	if err != nil {
		return err
	}
	if err = putFile("package.pub", pub); err != nil {
		return err
	}
	role := "begom-agent-" + id
	policy := `path "secret/data/begom/agents/` + id + `/*" { capabilities = ["read"] }`
	if err = api.call(ctx, "PUT", "/v1/sys/policies/acl/"+role, map[string]string{"policy": policy}, nil); err != nil {
		return err
	}
	if err = api.call(ctx, "POST", "/v1/auth/approle/role/"+role, map[string]any{"token_policies": []string{role}, "token_ttl": "5m", "token_max_ttl": "10m"}, nil); err != nil {
		return err
	}
	for _, suffix := range []string{"role-id", "secret-id"} {
		method := "GET"
		if suffix == "secret-id" {
			method = "POST"
		}
		var response struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		if err = api.call(ctx, method, "/v1/auth/approle/role/"+role+"/"+suffix, map[string]any{}, &response); err != nil {
			return err
		}
		var value string
		if err = json.Unmarshal(response.Data[strings.ReplaceAll(suffix, "-", "_")], &value); err != nil {
			return err
		}
		if err = putFile(id+"-"+suffix, []byte(value)); err != nil {
			return err
		}
	}
	return nil
}

// Commit a complete key before publishing its public counterpart. A retry can
// recover a missing public file directly from the durable private key.
func atomicIdentityFile(path string, data []byte) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".identity-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err = temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err = temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err = temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporary.Name(), path)
}
