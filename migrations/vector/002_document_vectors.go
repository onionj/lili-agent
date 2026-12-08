package vector

const documentVectors = `
CREATE TABLE document_vectors (
 collection TEXT NOT NULL, id TEXT NOT NULL, part INTEGER NOT NULL,
 session TEXT NOT NULL, digest BLOB NOT NULL, vec BLOB NOT NULL,
 PRIMARY KEY(collection,id,part)
) WITHOUT ROWID;
INSERT INTO document_vectors SELECT 'fact',id,0,'',digest,vec FROM fact_vectors;
DROP TABLE fact_vectors;
CREATE INDEX document_vector_session ON document_vectors(collection,session,id);
`
