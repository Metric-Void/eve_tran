CREATE TABLE sde_tables (
    table_key text PRIMARY KEY,
    source_id text NOT NULL,
    table_name text NOT NULL,
    version text NOT NULL,
    schema_hash text NOT NULL DEFAULT '',
    record_count integer NOT NULL DEFAULT 0 CHECK (record_count >= 0),
    document_count integer NOT NULL DEFAULT 0 CHECK (document_count >= 0),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sde_documents (
    table_key text NOT NULL REFERENCES sde_tables(table_key),
    document_key text NOT NULL,
    document jsonb NOT NULL,
    tokens text[] NOT NULL,
    PRIMARY KEY (table_key, document_key)
);
CREATE INDEX sde_documents_tokens ON sde_documents USING gin(tokens);

CREATE TABLE sde_datasets (
    generation text PRIMARY KEY,
    source_id text NOT NULL,
    release text NOT NULL,
    build_number bigint NOT NULL,
    manifest_etag text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE sde_dataset_tables (
    generation text NOT NULL REFERENCES sde_datasets(generation),
    table_name text NOT NULL,
    table_key text NOT NULL REFERENCES sde_tables(table_key),
    PRIMARY KEY (generation, table_name)
);

CREATE TABLE sde_active (
    source_id text PRIMARY KEY,
    generation text NOT NULL REFERENCES sde_datasets(generation),
    checked_at timestamptz NOT NULL DEFAULT now()
);
