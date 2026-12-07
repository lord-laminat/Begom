package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rychkin/Begom/internal/bootstrap"
	"github.com/rychkin/Begom/internal/config"
	"github.com/rychkin/Begom/internal/model"
	"github.com/rychkin/Begom/internal/provisioning"
	"golang.org/x/crypto/ssh"
)

const profile = "/state/profile"

var installation sync.Mutex

func main() {
	token, err := os.ReadFile(profile + "/secrets/provisioner-token")
	if err != nil {
		panic("provisioner identity unavailable")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /probe", probe)
	mux.HandleFunc("POST /install", install)
	server := &http.Server{Addr: ":8091", ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), append([]byte("Bearer "), token...)) != 1 {
			http.Error(w, "forbidden", 403)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
		mux.ServeHTTP(w, r)
	})}
	if server.ListenAndServe() != http.ErrServerClosed {
		os.Exit(1)
	}
}
func address(c provisioning.Credentials) (string, error) {
	if c.Port < 1 || c.Port > 65535 || strings.ContainsAny(c.Host, "/\x00\r\n") || c.Host == "" {
		return "", errors.New("invalid SSH address")
	}
	ips, err := net.LookupIP(c.Host)
	if err != nil || len(ips) == 0 {
		return "", errors.New("SSH host could not be resolved")
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return "", errors.New("local agents are forbidden")
		}
	}
	return ips[0].String(), nil
}
func probe(w http.ResponseWriter, r *http.Request) {
	var c provisioning.Credentials
	if json.NewDecoder(r.Body).Decode(&c) != nil {
		http.Error(w, "invalid request", 422)
		return
	}
	ip, err := address(c)
	if err != nil {
		http.Error(w, err.Error(), 422)
		return
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(ip, strconv.Itoa(c.Port)), 10*time.Second)
	if err != nil {
		http.Error(w, "SSH endpoint unavailable", 502)
		return
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	var key ssh.PublicKey
	_, _, _, _ = ssh.NewClientConn(conn, net.JoinHostPort(ip, strconv.Itoa(c.Port)), &ssh.ClientConfig{User: "begom-probe", HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error { key = k; return errors.New("host key collected") }})
	if key == nil {
		http.Error(w, "SSH host key unavailable", 502)
		return
	}
	json.NewEncoder(w).Encode(map[string]string{"host_key": string(ssh.MarshalAuthorizedKey(key)), "fingerprint": ssh.FingerprintSHA256(key)})
}
func install(w http.ResponseWriter, r *http.Request) {
	var in provisioning.Request
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Worker.Validate() != nil || in.UID < 11000 || in.UID > 60000 {
		http.Error(w, "invalid request", 422)
		return
	}
	installation.Lock()
	defer installation.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	worker, err := deploy(ctx, in)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	json.NewEncoder(w).Encode(worker)
}
func deploy(ctx context.Context, in provisioning.Request) (model.WorkerConfig, error) {
	w, c := in.Worker, in.Credentials
	fail := func(message string) (model.WorkerConfig, error) { return w, errors.New(message) }
	ip, err := address(c)
	if err != nil {
		return w, err
	}
	if c.User == "" || strings.ContainsAny(c.User, " /\r\n\x00") || ((c.Password == "") == (c.PrivateKey == "")) {
		return fail("provide SSH password or private key")
	}
	pin, _, _, _, err := ssh.ParseAuthorizedKey([]byte(c.HostKey))
	if err != nil {
		return fail("confirm SSH host key first")
	}
	coord := net.ParseIP(c.CoordinatorHost)
	if coord == nil || coord.IsLoopback() || coord.IsUnspecified() {
		return fail("provide a coordinator IP reachable from the worker")
	}

	// Store a stable worker bundle separately from ephemeral SSH credentials.
	bundle := filepath.Join(profile, "provisioned", w.ID)
	if err = os.MkdirAll(filepath.Join(bundle, "config"), 0700); err != nil {
		return fail("cannot prepare worker bundle")
	}
	if err = bootstrap.ProvisionIdentity(ctx, profile, w.ID, bundle); err != nil {
		return fail("cannot issue worker identity")
	}
	var coordinator config.Coordinator
	if err = config.Read(profile+"/config/coordinator.json", &coordinator); err != nil {
		return fail("coordinator profile unavailable")
	}
	agent := config.Agent{WorkerID: w.ID, CoordinatorURL: "https://coordinator:8444", TLS: config.TLS{Cert: "/etc/begom/agent.crt", Key: "/etc/begom/agent.key", CA: "/etc/begom/ca.crt"}, Storage: config.Storage{Root: "/srv/begom", MountPath: "/srv/begom", Mode: "nfs", VolumeID: coordinator.Storage.VolumeID, MinFreeBytes: w.MinFreeBytes}, Source: coordinator.Source, Threads: w.Threads, MetricsListen: ":9101", Bao: config.Bao{URL: "https://openbao:8200", CA: "/etc/begom/ca.crt", RoleIDFile: "/etc/begom/role-id", SecretIDFile: "/etc/begom/secret-id", Prefix: "begom/agents/" + w.ID}}
	if err = writeJSON(filepath.Join(bundle, "config", w.ID+".json"), agent); err != nil {
		return fail("cannot prepare agent configuration")
	}
	stage := filepath.Join(profile, "storage/staging", w.ID)
	if err = os.MkdirAll(stage, 0770); err != nil {
		return fail("cannot prepare staging")
	}
	if err = os.Chown(stage, in.UID, 10000); err != nil {
		return fail("cannot assign staging owner")
	}
	if err = os.Chmod(stage, os.ModeSetgid|0770); err != nil {
		return fail("cannot set staging permissions")
	}
	// A named publisher ACL survives descendants created by an agent whose
	// primary group is private. Peers never join the publisher group.
	if err = exec.CommandContext(ctx, "setfacl", "-m", "u:10000:rwx,d:u:10000:rwx", stage).Run(); err != nil {
		return fail("cannot grant publisher access to staging")
	}
	if err = authorize(ip); err != nil {
		return fail("cannot authorize NFS client")
	}
	temporary, err := os.MkdirTemp("", "begom-install-")
	if err != nil {
		return fail("temporary directory unavailable")
	}
	defer os.RemoveAll(temporary)
	known := "[" + ip + "]:" + strconv.Itoa(c.Port)
	if c.Port == 22 {
		known = ip
	}
	if err = os.WriteFile(filepath.Join(temporary, "known_hosts"), []byte(known+" "+strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pin)))+"\n"), 0600); err != nil {
		return fail("cannot prepare SSH host pin")
	}
	vars := map[string]any{"ansible_host": ip, "ansible_port": c.Port, "ansible_user": c.User, "begom_uid": in.UID, "begom_bundle": bundle, "begom_coordinator_host": coord.String(), "begom_volume_id": coordinator.Storage.VolumeID}
	machine, err := os.ReadFile("/host-machine-id")
	if err != nil {
		return fail("coordinator host identity unavailable")
	}
	vars["begom_host_machine_id"] = strings.TrimSpace(string(machine))
	vars["ansible_ssh_args"] = "-C -o ControlMaster=auto -o ControlPersist=15s -o ControlPath=" + filepath.Join(temporary, "ssh-%C")
	vars["ansible_ssh_common_args"] = "-F /dev/null -o StrictHostKeyChecking=yes -o UserKnownHostsFile=" + filepath.Join(temporary, "known_hosts")
	if in.Credentials.PrivateKey != "" {
		raw := []byte(in.Credentials.PrivateKey)
		if in.Credentials.Passphrase != "" {
			key, e := ssh.ParseRawPrivateKeyWithPassphrase(raw, []byte(in.Credentials.Passphrase))
			if e != nil {
				return fail("invalid SSH key")
			}
			block, e := ssh.MarshalPrivateKey(key, "")
			if e != nil {
				return fail("invalid SSH key")
			}
			raw = pem.EncodeToMemory(block)
		}
		if err = os.WriteFile(filepath.Join(temporary, "ssh_key"), raw, 0600); err != nil {
			return fail("cannot prepare SSH key")
		}
		vars["ansible_ssh_private_key_file"] = filepath.Join(temporary, "ssh_key")
	} else {
		passwordPath := filepath.Join(temporary, "ssh_password")
		if err = os.WriteFile(passwordPath, []byte(c.Password), 0600); err != nil {
			return fail("cannot prepare SSH credentials")
		}
		vars["ansible_password"] = "{{ lookup('ansible.builtin.file', '" + passwordPath + "', rstrip=False) }}"
	}
	if c.SudoPassword != "" {
		passwordPath := filepath.Join(temporary, "sudo_password")
		if err = os.WriteFile(passwordPath, []byte(c.SudoPassword), 0600); err != nil {
			return fail("cannot prepare sudo credentials")
		}
		vars["ansible_become_password"] = "{{ lookup('ansible.builtin.file', '" + passwordPath + "', rstrip=False) }}"
	}
	inventory := map[string]any{"all": map[string]any{"children": map[string]any{"agents": map[string]any{"hosts": map[string]any{w.ID: vars}}}}}
	if err = writeJSON(filepath.Join(temporary, "inventory.json"), inventory); err != nil {
		return fail("cannot prepare inventory")
	}
	cmd := exec.CommandContext(ctx, "ansible-playbook", "-i", filepath.Join(temporary, "inventory.json"), "/opt/begom/ansible/remote-agent.yml")
	cmd.Env = append(os.Environ(), "ANSIBLE_CONFIG=/opt/begom/ansible/ansible.cfg", "ANSIBLE_LOCAL_TEMP="+temporary, "ANSIBLE_LOG_PATH=/dev/null")
	// Ansible output can contain user-controlled values. Keep it private and expose
	// only fixed failure categories through the API.
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Run(); err != nil {
		task := "SSH connection"
		for _, line := range strings.Split(output.String(), "\n") {
			if strings.HasPrefix(line, "TASK [") {
				end := strings.Index(line, "]")
				if end > 6 {
					task = line[6:end]
				}
			}
		}
		return fail("Ansible failed at " + task + "; check SSH, sudo, coordinator connectivity and NFS")
	}
	readPub := func(kind string) string {
		b, _ := os.ReadFile(filepath.Join(bundle, "secrets", w.ID+"-"+kind+"-host.pub"))
		return string(b)
	}
	w.Host = ip
	w.SSHPort = 2222
	w.SSHUser = "begom-admin"
	w.SSHHostKey = readPub("ssh")
	w.SSHSecret = "begom/coordinator/ssh/" + w.ID
	w.StoragePath = "/srv/begom"
	w.TerminalSSH = model.TerminalSSH{Port: 2223, User: "begom-shell", HostKey: readPub("terminal"), Secret: "begom/coordinator/terminal/" + w.ID}
	return w, nil
}
func writeJSON(file string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(file, raw, 0600)
}
func authorize(ip string) error {
	file := profile + "/nfs-addresses.json"
	var addresses []string
	if raw, err := os.ReadFile(file); err == nil {
		if err = json.Unmarshal(raw, &addresses); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	found := false
	for _, a := range addresses {
		found = found || a == ip
	}
	if !found {
		addresses = append(addresses, ip)
	}
	if err := writeJSON(file, addresses); err != nil {
		return err
	}
	var conf strings.Builder
	conf.WriteString("EXPORT { Export_Id = 1; Path = /state/profile/storage; Pseudo = /begom; Access_Type = None; Squash = Root_Squash; SecType = sys; Protocols = 4; Transports = TCP; FSAL { Name = VFS; }\n")
	for _, a := range addresses {
		if net.ParseIP(a) == nil {
			return errors.New("invalid client address")
		}
		fmt.Fprintf(&conf, "CLIENT { Clients = %s; Access_Type = RW; }\n", a)
	}
	conf.WriteString("}\n")
	if err := os.WriteFile(profile+"/nfs-clients.next", []byte(conf.String()), 0644); err != nil {
		return err
	}
	return os.Rename(profile+"/nfs-clients.next", profile+"/nfs-clients.conf")
}
