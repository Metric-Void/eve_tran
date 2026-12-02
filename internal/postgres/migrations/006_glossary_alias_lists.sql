-- Each alias gets its own lookup row. Canonical localized names remain unchanged.
ALTER TABLE glossary_names DROP CONSTRAINT glossary_names_pkey;
ALTER TABLE glossary_names ADD PRIMARY KEY
    (generation,scope,document_id,language,kind,name);

-- Accept historical scalar documents as well as current explicit alias arrays.
CREATE FUNCTION glossary_slang_aliases(doc jsonb) RETURNS TABLE(value text)
LANGUAGE sql IMMUTABLE AS $$
    SELECT DISTINCT trimmed.value
    FROM jsonb_array_elements_text(
        CASE jsonb_typeof(doc->'slang')
            WHEN 'array' THEN doc->'slang'
            WHEN 'string' THEN to_jsonb(string_to_array(doc->>'slang',','))
            ELSE '[]'::jsonb
        END
    ) raw(value)
    CROSS JOIN LATERAL (
        SELECT regexp_replace(raw.value,'^[[:space:]]+|[[:space:]]+$','','g') AS value
    ) trimmed
    WHERE trimmed.value <> ''
$$;

CREATE OR REPLACE FUNCTION materialize_glossary_names() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
    SELECT NEW.generation,NEW.scope,NEW.document_id,n.key,'name',n.value,lower(normalize(n.value,NFKC))
    FROM jsonb_each_text(NEW.document->'names') n WHERE btrim(n.value)<>''
    ON CONFLICT DO NOTHING;
    INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
    SELECT NEW.generation,NEW.scope,NEW.document_id,'und','slang',a.value,lower(normalize(a.value,NFKC))
    FROM glossary_slang_aliases(NEW.document) a
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END $$;

-- Rebuild only derived alias lookup rows, never source documents or history.
DELETE FROM glossary_names WHERE kind='slang';
INSERT INTO glossary_names(generation,scope,document_id,language,kind,name,normalized_name)
SELECT g.generation,g.scope,g.document_id,'und','slang',a.value,lower(normalize(a.value,NFKC))
FROM glossary_documents g CROSS JOIN LATERAL glossary_slang_aliases(g.document) a
ON CONFLICT DO NOTHING;
