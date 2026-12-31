// Хранение проектов в PostgreSQL.
package main

import (
	"log"
	"strconv"
	"strings"

	"taskup/internal/pg"
)

// load читает проект целиком и проверяет роль. Чужой проект неотличим от несуществующего.
// lock=true блокирует строку проекта до конца транзакции: копии ядра меняют его по очереди.
func load(c *pg.Conn, pid, uid string, need int, lock bool) (*Project, error) {
	p := &Project{ID: pid, Members: map[string]string{}, Columns: []Column{}, Cards: []Card{}}
	q := `SELECT name FROM projects WHERE id=$1`
	if lock {
		q += ` FOR UPDATE`
	}
	rows, err := c.Query(q, pid)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errNotFound
	}
	p.Name = rows[0][0]
	if rows, err = c.Query(`SELECT user_id, role FROM project_members WHERE project_id=$1`, pid); err != nil {
		return nil, err
	}
	for _, r := range rows {
		p.Members[r[0]] = r[1]
	}
	have := roles[p.Members[uid]]
	if have == 0 {
		return nil, errNotFound
	}
	if have < need {
		return nil, errForbidden
	}
	if rows, err = c.Query(`SELECT id, title FROM board_columns WHERE project_id=$1 ORDER BY position`, pid); err != nil {
		return nil, err
	}
	for _, r := range rows {
		p.Columns = append(p.Columns, Column{r[0], r[1]})
	}
	if rows, err = c.Query(`SELECT id, column_id, title, description, to_char(due,'YYYY-MM-DD') FROM cards WHERE project_id=$1 ORDER BY position`, pid); err != nil {
		return nil, err
	}
	index := map[string]int{}
	for _, r := range rows {
		index[r[0]] = len(p.Cards)
		p.Cards = append(p.Cards, Card{ID: r[0], ColumnID: r[1], Title: r[2], Description: r[3], Due: r[4],
			Assignees: []string{}, Labels: []string{}, Comments: []Comment{}, Files: []File{}})
	}
	each := func(sql string, add func(*Card, []string)) error {
		rows, err := c.Query(sql, pid)
		for _, r := range rows {
			if i, ok := index[r[0]]; ok {
				add(&p.Cards[i], r)
			}
		}
		return err
	}
	const mine = ` JOIN cards k ON k.id=x.card_id WHERE k.project_id=$1 `
	if err := each(`SELECT x.card_id, x.label FROM card_labels x`+mine+`ORDER BY x.position`,
		func(k *Card, r []string) { k.Labels = append(k.Labels, r[1]) }); err != nil {
		return nil, err
	}
	if err := each(`SELECT card_id, user_id FROM card_assignees WHERE project_id=$1`,
		func(k *Card, r []string) { k.Assignees = append(k.Assignees, r[1]) }); err != nil {
		return nil, err
	}
	if err := each(`SELECT x.card_id, x.author, x.body, x.created_at, x.id FROM comments x`+mine+`ORDER BY x.id`,
		func(k *Card, r []string) {
			at, _ := strconv.ParseInt(r[3], 10, 64)
			id, _ := strconv.ParseInt(r[4], 10, 64)
			k.Comments = append(k.Comments, Comment{id, r[1], r[2], at})
		}); err != nil {
		return nil, err
	}
	if err := each(`SELECT x.card_id, x.id, x.name, x.size FROM attachments x`+mine+`ORDER BY x.name`,
		func(k *Card, r []string) {
			size, _ := strconv.Atoi(r[3])
			k.Files = append(k.Files, File{r[1], r[2], size})
		}); err != nil {
		return nil, err
	}
	return p, nil
}

// save записывает состояние проекта. Вызывается внутри транзакции после load с блокировкой.
// Удаление карточки каскадно удаляет метки, комментарии и вложения.
func save(c *pg.Conn, p *Project) (err error) {
	do := func(sql string, args ...any) {
		if err == nil {
			_, err = c.Query(sql, args...)
		}
	}
	do(`INSERT INTO projects (id, name) VALUES ($1,$2) ON CONFLICT (id) DO UPDATE SET name=EXCLUDED.name`, p.ID, p.Name)
	var members, columns, cards []string
	for uid, role := range p.Members {
		members = append(members, uid)
		do(`INSERT INTO project_members (project_id, user_id, role) VALUES ($1,$2,$3)
			ON CONFLICT (project_id, user_id) DO UPDATE SET role=EXCLUDED.role`, p.ID, uid, role)
	}
	for i, col := range p.Columns {
		columns = append(columns, col.ID)
		do(`INSERT INTO board_columns (id, project_id, title, position) VALUES ($1,$2,$3,$4)
			ON CONFLICT (id) DO UPDATE SET title=EXCLUDED.title, position=EXCLUDED.position`, col.ID, p.ID, col.Title, i)
	}
	for i, k := range p.Cards {
		cards = append(cards, k.ID)
		var due any
		if k.Due != "" {
			due = k.Due
		}
		do(`INSERT INTO cards (id, project_id, column_id, title, description, due, position) VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT (id) DO UPDATE SET column_id=EXCLUDED.column_id, title=EXCLUDED.title,
			description=EXCLUDED.description, due=EXCLUDED.due, position=EXCLUDED.position`,
			k.ID, p.ID, k.ColumnID, k.Title, k.Description, due, i)
		do(`DELETE FROM card_labels WHERE card_id=$1`, k.ID)
		for j, l := range k.Labels {
			do(`INSERT INTO card_labels (card_id, position, label) VALUES ($1,$2,$3)`, k.ID, j, l)
		}
		do(`DELETE FROM card_assignees WHERE card_id=$1`, k.ID)
		for _, u := range k.Assignees {
			do(`INSERT INTO card_assignees (project_id, card_id, user_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, p.ID, k.ID, u)
		}
		for _, m := range k.Comments {
			if m.ID == 0 { // новый комментарий
				do(`INSERT INTO comments (card_id, author, body, created_at) VALUES ($1,$2,$3,$4)`, k.ID, m.Author, m.Text, m.At)
			}
		}
	}
	// идентификаторы состоят из A-Z a-z 0-9 - _, запятых в них нет
	gone := func(table, column string, keep []string) {
		do(`DELETE FROM `+table+` WHERE project_id=$1 AND NOT (`+column+` = ANY(string_to_array($2, ',')))`,
			p.ID, strings.Join(keep, ","))
	}
	gone("cards", "id", cards)
	gone("board_columns", "id", columns)
	gone("project_members", "user_id", members)
	return err
}

func (a *app) view(pid, uid string) (p *Project, err error) {
	err = a.db.With(func(c *pg.Conn) error {
		// единый снимок данных для всех SELECT
		return c.Tx("BEGIN ISOLATION LEVEL REPEATABLE READ", func() error {
			p, err = load(c, pid, uid, viewer, false)
			return err
		})
	})
	return
}

// update меняет проект в транзакции. after выполняется в ней же после сохранения.
func (a *app) update(pid, uid string, need int, f func(*Project) error, after ...func(*pg.Conn) error) (p *Project, err error) {
	err = a.db.With(func(c *pg.Conn) error {
		return c.Tx("BEGIN", func() error {
			if p, err = load(c, pid, uid, need, true); err != nil {
				return err
			}
			if err := f(p); err != nil {
				return err
			}
			if err := save(c, p); err != nil {
				return err
			}
			for _, g := range after {
				if err := g(c); err != nil {
					return err
				}
			}
			// перечитываем: вернуть клиенту то, что реально лежит в БД
			p, err = load(c, pid, uid, viewer, false)
			return err
		})
	})
	if err != nil {
		if _, ok := err.(apiError); !ok {
			log.Println("db:", err)
		}
	}
	return
}
