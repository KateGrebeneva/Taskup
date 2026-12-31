-- Обсуждение и вложения.
CREATE TABLE comments (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    card_id    text   NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    author     text   NOT NULL,
    body       text   NOT NULL,
    created_at bigint NOT NULL
);
CREATE INDEX comments_card_idx ON comments (card_id);

CREATE TABLE attachments (
    id      text  PRIMARY KEY,
    card_id text  NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    name    text  NOT NULL,
    size    int   NOT NULL,
    data    bytea NOT NULL
);
CREATE INDEX attachments_card_idx ON attachments (card_id);
