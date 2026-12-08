CREATE SEQUENCE worker_uid_sequence MINVALUE 11000 MAXVALUE 60000 START 11000;
CREATE TABLE worker_provisioning (
 worker_id text PRIMARY KEY REFERENCES workers(id),
 service_uid integer NOT NULL UNIQUE DEFAULT nextval('worker_uid_sequence')
);
CREATE TABLE worker_deployments (
 id text PRIMARY KEY,
 worker_id text NOT NULL REFERENCES workers(id),
 actor_id text NOT NULL REFERENCES users(id),
 state text NOT NULL DEFAULT 'pending',
 error_code text NOT NULL DEFAULT '',
 enabled_after boolean NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX one_active_worker_deployment ON worker_deployments(worker_id) WHERE state IN ('pending','installing','registering');
