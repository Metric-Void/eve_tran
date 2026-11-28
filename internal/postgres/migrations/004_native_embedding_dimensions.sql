-- Exact pgvector cosine scans support up to 16,000 dimensions. The 2,000
-- dimension limit applies to vector ANN indexes, which are not used here.
ALTER TABLE embedding_profiles DROP CONSTRAINT embedding_profiles_dimensions_check;
ALTER TABLE embedding_profiles ADD CONSTRAINT embedding_profiles_dimensions_check
    CHECK (dimensions BETWEEN 1 AND 16000);

ALTER TABLE embedding_cache DROP CONSTRAINT embedding_cache_embedding_check;
ALTER TABLE embedding_cache ADD CONSTRAINT embedding_cache_dimensions
    CHECK (public.vector_dims(embedding) BETWEEN 1 AND 16000);

ALTER TABLE document_embeddings DROP CONSTRAINT document_embeddings_dimensions_check;
ALTER TABLE document_embeddings ADD CONSTRAINT document_embeddings_dimensions_check
    CHECK (dimensions BETWEEN 1 AND 16000);
