-- Names are lookup keys; descriptions remain separate disambiguation payload.
-- The tables are rebuildable projections of immutable glossary/SDE documents.
CREATE TABLE sde_names (
    table_key text NOT NULL,
    document_key text NOT NULL,
    language text NOT NULL,
    name text NOT NULL,
    normalized_name text NOT NULL,
    PRIMARY KEY (table_key,document_key,language),
    FOREIGN KEY (table_key,document_key) REFERENCES sde_documents(table_key,document_key)
);
CREATE INDEX sde_names_lookup ON sde_names(normalized_name,language);

CREATE TABLE glossary_names (
    generation text NOT NULL,
    scope text NOT NULL,
    document_id text NOT NULL,
    language text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('name','slang')),
    name text NOT NULL,
    normalized_name text NOT NULL,
    PRIMARY KEY (generation,scope,document_id,language,kind),
    FOREIGN KEY (generation,scope,document_id)
        REFERENCES glossary_documents(generation,scope,document_id)
);
CREATE INDEX glossary_names_lookup ON glossary_names(generation,scope,normalized_name,language);

CREATE FUNCTION materialize_sde_names() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO sde_names(table_key,document_key,language,name,normalized_name)
    SELECT NEW.table_key,NEW.document_key,n.key,n.value,lower(normalize(n.value,NFKC))
    FROM jsonb_each_text(NEW.document->'names') n WHERE btrim(n.value)<>''
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END $$;
CREATE TRIGGER sde_name_projection AFTER INSERT ON sde_documents
    FOR EACH ROW EXECUTE FUNCTION materialize_sde_names();

CREATE FUNCTION materialize_glossary_names() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
    SELECT NEW.generation,NEW.scope,NEW.document_id,n.key,'name',n.value,lower(normalize(n.value,NFKC))
    FROM jsonb_each_text(NEW.document->'names') n WHERE btrim(n.value)<>''
    ON CONFLICT DO NOTHING;
    IF COALESCE(NEW.document->>'slang','')<>'' THEN
        INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
        VALUES (NEW.generation,NEW.scope,NEW.document_id,'und','slang',NEW.document->>'slang',
            lower(normalize(NEW.document->>'slang',NFKC))) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER glossary_name_projection AFTER INSERT ON glossary_documents
    FOR EACH ROW EXECUTE FUNCTION materialize_glossary_names();

-- Backfill existing generations. No download, provider call or vector rebuild.
INSERT INTO sde_names(table_key,document_key,language,name,normalized_name)
SELECT e.table_key,e.document_key,n.key,n.value,lower(normalize(n.value,NFKC))
FROM sde_documents e CROSS JOIN LATERAL jsonb_each_text(e.document->'names') n
WHERE btrim(n.value)<>'';
INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
SELECT g.generation,g.scope,g.document_id,n.key,'name',n.value,lower(normalize(n.value,NFKC))
FROM glossary_documents g CROSS JOIN LATERAL jsonb_each_text(g.document->'names') n
WHERE btrim(n.value)<>'';
INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
SELECT generation,scope,document_id,'und','slang',document->>'slang',
    lower(normalize(document->>'slang',NFKC))
FROM glossary_documents WHERE COALESCE(document->>'slang','')<>'';
