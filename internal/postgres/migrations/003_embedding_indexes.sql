CREATE TABLE embedding_profiles (
    profile text PRIMARY KEY,
    model text NOT NULL,
    dimensions integer NOT NULL CHECK (dimensions BETWEEN 1 AND 2000),
    preprocessing text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- Cache reuse is restricted to the same scope and vector space. Public SDE uses
-- the empty scope, distinct from the shared/user glossary scopes.
CREATE TABLE embedding_cache (
    profile text NOT NULL REFERENCES embedding_profiles(profile),
    scope text NOT NULL,
    content_hash text NOT NULL,
    embedding public.vector NOT NULL CHECK (public.vector_dims(embedding) BETWEEN 1 AND 2000)
        CHECK (public.vector_norm(embedding) > 0),
    PRIMARY KEY(profile,scope,content_hash)
);

CREATE TABLE embedding_indexes (
    index_id text PRIMARY KEY,
    profile text NOT NULL REFERENCES embedding_profiles(profile),
    glossary_generation text NOT NULL REFERENCES glossary_generations(revision),
    sde_generation text NOT NULL,
    complete boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    completed_at timestamptz
);

CREATE TABLE embedding_index_documents (
    index_id text NOT NULL REFERENCES embedding_indexes(index_id),
    source text NOT NULL CHECK (source IN ('glossary','sde')),
    scope text NOT NULL,
    document_id text NOT NULL,
    content_hash text NOT NULL,
    PRIMARY KEY(index_id,source,scope,document_id)
);
CREATE INDEX embedding_pending ON embedding_index_documents(index_id,scope,content_hash);
