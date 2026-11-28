CREATE TABLE glossary_generations (
    revision text PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE glossary_documents (
    generation text NOT NULL REFERENCES glossary_generations(revision),
    scope text NOT NULL,
    document_id text NOT NULL,
    document jsonb NOT NULL,
    tokens text[] NOT NULL,
    content_hash text NOT NULL,
    PRIMARY KEY (generation, scope, document_id)
);
CREATE INDEX glossary_documents_tokens ON glossary_documents USING gin (tokens);

CREATE TABLE document_embeddings (
    generation text NOT NULL,
    scope text NOT NULL,
    document_id text NOT NULL,
    model text NOT NULL,
    dimensions integer NOT NULL CHECK (dimensions BETWEEN 1 AND 2000),
    embedding public.vector NOT NULL,
    PRIMARY KEY (generation, scope, document_id, model),
    FOREIGN KEY (generation, scope, document_id)
        REFERENCES glossary_documents(generation, scope, document_id),
    CHECK (public.vector_dims(embedding) = dimensions),
    CHECK (public.vector_norm(embedding) > 0)
);
CREATE INDEX document_embeddings_scope
    ON document_embeddings (generation, scope, model, dimensions);
