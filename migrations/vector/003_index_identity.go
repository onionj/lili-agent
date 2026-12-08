package vector

const indexIdentity = `
CREATE TABLE index_identity (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 fingerprint BLOB NOT NULL
);
`
