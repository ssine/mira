package foundation

const accountConnectionsSQL = `CREATE TABLE mira_account_connections (
 node_id uuid NOT NULL REFERENCES codex_nodes(node_id),
 node_account_id uuid NOT NULL,
 event_id text NOT NULL CHECK(length(event_id)=64),
 started_at timestamptz NOT NULL,
 observed_at timestamptz NOT NULL DEFAULT now(),
 record jsonb NOT NULL,
 PRIMARY KEY (node_id,event_id)
);
CREATE INDEX mira_account_connections_history ON mira_account_connections(node_account_id,started_at DESC,event_id DESC);`
