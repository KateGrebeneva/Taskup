-- Колонки, карточки, метки и исполнители.
CREATE TABLE board_columns (
    id         text PRIMARY KEY,
    project_id text NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    title      text NOT NULL,
    position   int  NOT NULL,
    UNIQUE (project_id, id)
);

CREATE TABLE cards (
    id          text PRIMARY KEY,
    project_id  text NOT NULL,
    column_id   text NOT NULL,
    title       text NOT NULL,
    description text NOT NULL DEFAULT '',
    due         date,
    position    int  NOT NULL,
    -- карточка не может оказаться в колонке чужого проекта
    FOREIGN KEY (project_id, column_id) REFERENCES board_columns (project_id, id) ON DELETE CASCADE,
    UNIQUE (project_id, id)
);
CREATE INDEX cards_project_idx ON cards (project_id, position);

CREATE TABLE card_labels (
    card_id  text NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    position int  NOT NULL,
    label    text NOT NULL,
    PRIMARY KEY (card_id, position)
);

CREATE TABLE card_assignees (
    project_id text NOT NULL,
    card_id    text NOT NULL,
    user_id    text NOT NULL,
    PRIMARY KEY (card_id, user_id),
    FOREIGN KEY (project_id, card_id) REFERENCES cards (project_id, id) ON DELETE CASCADE,
    -- исполнителем может быть только участник проекта
    FOREIGN KEY (project_id, user_id) REFERENCES project_members (project_id, user_id) ON DELETE CASCADE
);
