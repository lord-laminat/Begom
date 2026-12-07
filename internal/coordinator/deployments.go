package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rychkin/Begom/internal/auth"
	"github.com/rychkin/Begom/internal/db"
	"github.com/rychkin/Begom/internal/model"
	"github.com/rychkin/Begom/internal/provisioning"
)

func (s *Server) provisionCall(ctx context.Context, route string, input, output any) error {
	endpoint := os.Getenv("BEGOM_PROVISIONER_URL")
	if endpoint == "" {
		return errors.New("provisioning unavailable")
	}
	token, err := os.ReadFile("/state/profile/secrets/provisioner-token")
	if err != nil {
		return err
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint+route, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+string(token))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 16 * time.Minute, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(req)
	if err != nil {
		return errors.New("provisioning service unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != 200 {
		message, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return errors.New(strings.TrimSpace(string(message)))
	}
	return json.NewDecoder(io.LimitReader(response.Body, 128<<10)).Decode(output)
}
func (s *Server) probeSSH(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !u.Admin() {
		s.denied(w, r)
		return
	}
	var input provisioning.Credentials
	if _, err := s.decode(w, r, &input); err != nil {
		s.fail(w, r, err)
		return
	}
	var output map[string]string
	if err := s.provisionCall(r.Context(), "/probe", input, &output); err != nil {
		s.fail(w, r, db.Bad("ssh_probe_failed", "SSH endpoint unavailable or local agent address"))
		return
	}
	s.json(w, 200, output)
}
func (s *Server) deployWorker(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !u.Admin() {
		s.denied(w, r)
		return
	}
	var input provisioning.Credentials
	raw, err := s.decode(w, r, &input)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	worker, err := s.Store.GetWorker(r.Context(), r.PathValue("workerId"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if input.HostKey == "" || input.CoordinatorHost == "" {
		s.fail(w, r, db.Bad("deployment_parameters_required", "Confirm the SSH host key and provide the coordinator address"))
		return
	}
	var id string
	committed := s.mutate(w, r, u.ID, raw, func(tx pgx.Tx) (any, int, error) {
		var desiredEnabled bool
		if err := tx.QueryRow(r.Context(), "SELECT COALESCE((config->>'enabled')::boolean,enabled) FROM workers WHERE id=$1 FOR UPDATE", worker.ID).Scan(&desiredEnabled); err != nil {
			return nil, 0, err
		}
		var active bool
		if err := tx.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM worker_deployments WHERE worker_id=$1 AND state IN ('pending','installing','registering'))", worker.ID).Scan(&active); err != nil {
			return nil, 0, err
		}
		if active {
			return nil, 0, db.Conflict("deployment_in_progress")
		}
		var busy bool
		if err := tx.QueryRow(r.Context(), "SELECT EXISTS(SELECT 1 FROM range_chunks WHERE leased_by=$1 AND status='leased') OR EXISTS(SELECT 1 FROM worker_actions WHERE worker_id=$1 AND state IN ('pending','running'))", worker.ID).Scan(&busy); err != nil {
			return nil, 0, err
		}
		if busy {
			return nil, 0, db.Conflict("worker_busy")
		}
		id = model.NewID()
		if _, err := tx.Exec(r.Context(), "INSERT INTO worker_provisioning(worker_id) VALUES($1) ON CONFLICT DO NOTHING", worker.ID); err != nil {
			return nil, 0, err
		}
		if _, err := tx.Exec(r.Context(), "INSERT INTO worker_deployments(id,worker_id,actor_id,enabled_after) VALUES($1,$2,$3,$4)", id, worker.ID, u.ID, desiredEnabled); err != nil {
			return nil, 0, err
		}
		if _, err := tx.Exec(r.Context(), "UPDATE workers SET enabled=false WHERE id=$1", worker.ID); err != nil {
			return nil, 0, err
		}
		if err := db.Audit(r.Context(), tx, u.ID, "worker.deploy", worker.ID, r.Header.Get("X-Request-ID"), map[string]string{"deployment_id": id}); err != nil {
			return nil, 0, err
		}
		return map[string]string{"deployment_id": id, "state": "pending"}, 202, nil
	})
	if committed && id != "" {
		// Credentials are never stored in SQL or the operation's public response.
		encoded, _ := json.Marshal(input)
		if err = s.Secrets.Put(context.Background(), "begom/coordinator/provisioning/"+id, map[string]string{"credentials": string(encoded)}); err != nil {
			s.finishDeployment(id, "failed", "secret_service_unavailable")
			return
		}
		go s.runDeployment(id, worker.WorkerConfig)
	}
}
func (s *Server) deployments(w http.ResponseWriter, r *http.Request, u auth.User) {
	if !u.Admin() {
		s.denied(w, r)
		return
	}
	rows, err := s.Store.Pool.Query(r.Context(), "SELECT id,state,error_code,created_at FROM worker_deployments WHERE worker_id=$1 ORDER BY created_at DESC LIMIT 50", r.PathValue("workerId"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer rows.Close()
	output := []map[string]any{}
	for rows.Next() {
		var id, state, code string
		var at time.Time
		if err = rows.Scan(&id, &state, &code, &at); err != nil {
			s.fail(w, r, err)
			return
		}
		output = append(output, map[string]any{"deployment_id": id, "state": state, "error_code": code, "created_at": at})
	}
	if err = rows.Err(); err != nil {
		s.fail(w, r, err)
		return
	}
	s.json(w, 200, map[string]any{"deployments": output})
}
func (s *Server) finishDeployment(id, state, code string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := s.Store.Pool.Exec(ctx, "UPDATE worker_deployments SET state=$2,error_code=$3,updated_at=clock_timestamp() WHERE id=$1 AND state IN ('pending','installing','registering')", id, state, code)
	if err != nil {
		s.Log.Warn("deployment outcome awaits recovery", "error_code", "database_unavailable")
	}
	// Replace ephemeral bootstrap credentials once an attempt has ended.
	_ = s.Secrets.Put(ctx, "begom/coordinator/provisioning/"+id, map[string]string{"credentials": ""})
}
func (s *Server) runDeployment(id string, worker model.WorkerConfig) {
	ctx, cancel := context.WithTimeout(context.Background(), 17*time.Minute)
	defer cancel()
	defer func() {
		if recover() != nil {
			s.finishDeployment(id, "failed", "deployment_interrupted")
		}
	}()
	tag, err := s.Store.Pool.Exec(ctx, "UPDATE worker_deployments SET state='installing',updated_at=clock_timestamp() WHERE id=$1 AND state='pending'", id)
	if err != nil || tag.RowsAffected() != 1 {
		return
	}
	values, err := s.Secrets.Get(ctx, "begom/coordinator/provisioning/"+id)
	if err != nil {
		s.finishDeployment(id, "failed", "credentials_unavailable")
		return
	}
	var credentials provisioning.Credentials
	if json.Unmarshal([]byte(values["credentials"]), &credentials) != nil {
		s.finishDeployment(id, "failed", "credentials_unavailable")
		return
	}
	var uid int
	if err = s.Store.Pool.QueryRow(ctx, "SELECT service_uid FROM worker_provisioning WHERE worker_id=$1", worker.ID).Scan(&uid); err != nil {
		s.finishDeployment(id, "failed", "database_unavailable")
		return
	}
	worker.StoragePath = "/srv/begom"
	if err = s.Store.Pool.QueryRow(ctx, "SELECT enabled_after FROM worker_deployments WHERE id=$1", id).Scan(&worker.Enabled); err != nil {
		s.finishDeployment(id, "failed", "database_unavailable")
		return
	}
	_, err = s.Store.Pool.Exec(ctx, "UPDATE workers SET config=$2,session_id='',last_heartbeat=NULL WHERE id=$1", worker.ID, db.JSON(worker))
	if err != nil {
		s.finishDeployment(id, "failed", "database_unavailable")
		return
	}
	started := time.Now()
	var configured model.WorkerConfig
	err = s.provisionCall(ctx, "/install", provisioning.Request{Credentials: credentials, Worker: worker, UID: uid}, &configured)
	if err != nil {
		s.finishDeployment(id, "failed", "ansible_installation_failed: "+err.Error())
		return
	}
	var active bool
	if !s.Dispatch.Epoch.Owns() {
		s.finishDeployment(id, "failed", "deployment_interrupted")
		return
	}
	if err = s.Store.Pool.QueryRow(ctx, "SELECT state='installing' FROM worker_deployments WHERE id=$1", id).Scan(&active); err != nil || !active {
		return
	}
	configured.Enabled = worker.Enabled
	_, err = s.Store.Pool.Exec(ctx, "UPDATE workers SET config=$2 WHERE id=$1", worker.ID, db.JSON(configured))
	if err != nil {
		s.finishDeployment(id, "failed", "database_unavailable")
		return
	}
	_, err = s.Store.Pool.Exec(ctx, "UPDATE worker_deployments SET state='registering',updated_at=clock_timestamp() WHERE id=$1", id)
	if err != nil {
		s.finishDeployment(id, "failed", "database_unavailable")
		return
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		fresh, err := s.Store.GetWorker(ctx, worker.ID)
		if err == nil && fresh.LastHeartbeat != nil && fresh.LastHeartbeat.After(started) && time.Since(*fresh.LastHeartbeat) < 5*time.Second && fresh.Version == model.Version && fresh.Metrics.StorageHealthy {
			_, err = s.Store.Pool.Exec(ctx, "UPDATE workers SET enabled=(SELECT enabled_after FROM worker_deployments WHERE id=$2) WHERE id=$1", worker.ID, id)
			if err != nil {
				s.finishDeployment(id, "failed", "database_unavailable")
				return
			}
			s.finishDeployment(id, "completed", "")
			return
		}
		select {
		case <-ctx.Done():
			s.finishDeployment(id, "failed", "registration_timeout")
			return
		case <-time.After(time.Second):
		}
	}
	s.finishDeployment(id, "failed", "registration_timeout")
}

func (s *Server) recoverDeployments(ctx context.Context) error {
	rows, err := s.Store.Pool.Query(ctx, "UPDATE worker_deployments SET state='failed',error_code='deployment_interrupted',updated_at=clock_timestamp() WHERE state IN ('pending','installing','registering') RETURNING id")
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err = rows.Err(); err != nil {
		return err
	}
	if s.Secrets != nil {
		for _, id := range ids {
			if err = s.Secrets.Put(ctx, "begom/coordinator/provisioning/"+id, map[string]string{"credentials": ""}); err != nil {
				return err
			}
		}
	}
	return nil
}
