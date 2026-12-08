package vector

const initialSchema = `
CREATE TABLE IF NOT EXISTS fact_vectors (
    id TEXT PRIMARY KEY,
    digest BLOB NOT NULL,
    vec BLOB NOT NULL
);

-- Also check that a pre-versioned table has the columns this index uses.
SELECT id, digest, vec FROM fact_vectors LIMIT 0;
`
