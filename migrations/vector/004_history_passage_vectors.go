package vector

const historyPassageVectors = `
CREATE TABLE history_passage_vectors (
    message_id TEXT NOT NULL,
    part INTEGER NOT NULL,
    passage_digest BLOB NOT NULL,
    vec BLOB NOT NULL,
    UNIQUE(message_id, part, passage_digest)
);

CREATE TRIGGER delete_history_passage_vectors AFTER DELETE ON document_vectors
WHEN OLD.collection = 'history'
BEGIN
    DELETE FROM history_passage_vectors WHERE message_id = OLD.id AND part = OLD.part;
END;

CREATE TRIGGER replace_history_passage_vectors AFTER UPDATE OF digest ON document_vectors
WHEN OLD.collection = 'history' AND OLD.digest <> NEW.digest
BEGIN
    DELETE FROM history_passage_vectors WHERE message_id = OLD.id AND part = OLD.part;
END;
`
