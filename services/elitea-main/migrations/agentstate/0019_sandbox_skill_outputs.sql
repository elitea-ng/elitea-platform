-- Durable cross-replica staging for inspected /workspace/out skill-script artifacts.
-- Fenced writes occur before Phase::Completed and before container/Pod cleanup.
CREATE TABLE elitea_runtime.sandbox_skill_outputs (
    tenant_id TEXT NOT NULL CHECK (octet_length(tenant_id) BETWEEN 1 AND 256),
    project_id INTEGER NOT NULL CHECK (project_id > 0),
    job_key BYTEA NOT NULL CHECK (octet_length(job_key) = 32),
    request_digest BYTEA NOT NULL CHECK (octet_length(request_digest) = 32),
    output_manifest_sha256 TEXT NOT NULL CHECK (output_manifest_sha256 ~ '^[a-f0-9]{64}$'),
    file_index INTEGER NOT NULL CHECK (file_index >= 0 AND file_index < 32),
    path TEXT NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 256),
    sha256 TEXT NOT NULL CHECK (sha256 ~ '^[a-f0-9]{64}$'),
    size_bytes BIGINT NOT NULL CHECK (size_bytes >= 0 AND size_bytes <= 26214400),
    content BYTEA NOT NULL CHECK (octet_length(content) = size_bytes),
    created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (tenant_id, project_id, job_key, file_index),
    FOREIGN KEY (tenant_id, project_id, job_key)
        REFERENCES elitea_runtime.sandbox_jobs (tenant_id, project_id, job_key)
        ON DELETE CASCADE
);
CREATE INDEX sandbox_skill_outputs_created
    ON elitea_runtime.sandbox_skill_outputs (created_at);
