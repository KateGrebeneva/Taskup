// Ресурсный сервер ядра: проекты, колонки, карточки, участники, вложения.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"taskup/internal/kit"
	"taskup/internal/pg"
	"taskup/migrations"
)

const (
	maxFile = 2 << 20
	viewer  = 1
	editor  = 2
	owner   = 3
)

var userID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var roles = map[string]int{"viewer": viewer, "editor": editor, "owner": owner}

type Column struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type Comment struct {
	ID     int64  `json:"-"`
	Author string `json:"author"`
	Text   string `json:"text"`
	At     int64  `json:"at"`
}

type File struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

type Card struct {
	ID          string    `json:"id"`
	ColumnID    string    `json:"column_id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	Assignees   []string  `json:"assignees"`
	Due         string    `json:"due"`
	Labels      []string  `json:"labels"`
	Comments    []Comment `json:"comments"`
	Files       []File    `json:"files"`
}

// Project хранится одним документом; порядок карточек = порядок в срезе.
type Project struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Members map[string]string `json:"members"`
	Columns []Column          `json:"columns"`
	Cards   []Card            `json:"cards"`
}

type apiError struct {
	code int
	msg  string
}

func (e apiError) Error() string { return e.msg }

var (
	errNotFound  = apiError{404, "not_found"}
	errForbidden = apiError{403, "forbidden"}
	errBad       = apiError{400, "invalid_request"}
)

type app struct {
	db     *pg.DB
	issuer string
	keys   *kit.JWKS
}

type handler func(w http.ResponseWriter, r *http.Request, uid string)

// auth проверяет access-токен: подпись, aud и scope.
func (a *app) auth(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c, err := kit.Verify(kit.Bearer(r), a.issuer, a.keys.Key)
		if err != nil || c.Aud != "urn:core:internal" {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			kit.Fail(w, 401, "invalid_token")
			return
		}
		if !c.Has("core:read:write") {
			kit.Fail(w, 403, "insufficient_scope")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 3<<20)
		h(w, r, c.Sub)
	}
}

func reply(w http.ResponseWriter, v any, err error) {
	var e apiError
	switch {
	case err == nil:
		kit.JSON(w, 200, v)
	case errors.As(err, &e):
		kit.Fail(w, e.code, e.msg)
	default:
		kit.Fail(w, 500, "server_error")
	}
}

func decode(r *http.Request, v any) error {
	if json.NewDecoder(r.Body).Decode(v) != nil {
		return errBad
	}
	return nil
}

func title(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 600 {
		return "", errBad
	}
	return s, nil
}

func (a *app) list(w http.ResponseWriter, _ *http.Request, uid string) {
	out := []map[string]any{}
	err := a.db.With(func(c *pg.Conn) error {
		rows, err := c.Query(`SELECT p.id, p.name, m.role, (SELECT count(*) FROM cards k WHERE k.project_id=p.id)
			FROM projects p JOIN project_members m ON m.project_id=p.id WHERE m.user_id=$1 ORDER BY p.name`, uid)
		for _, r := range rows {
			n, _ := strconv.Atoi(r[3])
			out = append(out, map[string]any{"id": r[0], "name": r[1], "role": r[2], "cards": n})
		}
		return err
	})
	reply(w, out, err)
}

func (a *app) create(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct{ Name string }
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	name, err := title(in.Name)
	if err != nil {
		reply(w, nil, err)
		return
	}
	p := Project{ID: kit.Random(12), Name: name, Members: map[string]string{uid: "owner"}, Cards: []Card{}}
	for _, t := range []string{"Сделать", "В работе", "Готово"} {
		p.Columns = append(p.Columns, Column{kit.Random(9), t})
	}
	err = a.db.With(func(c *pg.Conn) error {
		return c.Tx("BEGIN", func() error { return save(c, &p) })
	})
	reply(w, p, err)
}

func (a *app) get(w http.ResponseWriter, r *http.Request, uid string) {
	p, err := a.view(r.PathValue("p"), uid)
	reply(w, p, err)
}

func (a *app) rename(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct{ Name string }
	err := decode(r, &in)
	var p *Project
	if err == nil {
		p, err = a.update(r.PathValue("p"), uid, owner, func(p *Project) (e error) { p.Name, e = title(in.Name); return })
	}
	reply(w, p, err)
}

func (a *app) remove(w http.ResponseWriter, r *http.Request, uid string) {
	pid := r.PathValue("p")
	err := a.db.With(func(c *pg.Conn) error {
		return c.Tx("BEGIN", func() error {
			if _, err := load(c, pid, uid, owner, true); err != nil {
				return err
			}
			_, err := c.Query(`DELETE FROM projects WHERE id=$1`, pid) // остальное удалится каскадно
			return err
		})
	})
	reply(w, map[string]bool{"ok": true}, err)
}

func (a *app) setMember(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	pid := r.PathValue("p")
	err := decode(r, &in)
	if err == nil && (roles[in.Role] == 0 || !userID.MatchString(in.UserID) || in.UserID == uid) {
		err = errBad // свою роль менять нельзя: проект не останется без владельца
	}
	if err == nil {
		// ядро не читает базу пользователей: ID копируют из профиля
		_, err = a.update(pid, uid, owner, func(p *Project) error { p.Members[in.UserID] = in.Role; return nil })
	}
	reply(w, map[string]bool{"ok": true}, err)
}

func (a *app) delMember(w http.ResponseWriter, r *http.Request, uid string) {
	pid, target := r.PathValue("p"), r.PathValue("u")
	var err error
	if target == uid {
		err = errBad
	} else {
		_, err = a.update(pid, uid, owner, func(p *Project) error {
			delete(p.Members, target)
			for i := range p.Cards {
				p.Cards[i].Assignees = slices.DeleteFunc(p.Cards[i].Assignees, func(s string) bool { return s == target })
			}
			return nil
		})
	}
	reply(w, map[string]bool{"ok": true}, err)
}

// edit - обёртка для изменений, доступных редактору.
func (a *app) edit(w http.ResponseWriter, r *http.Request, uid string, f func(*Project) error) {
	p, err := a.update(r.PathValue("p"), uid, editor, f)
	reply(w, p, err)
}

func (a *app) addColumn(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct{ Title string }
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	a.edit(w, r, uid, func(p *Project) error {
		t, err := title(in.Title)
		if err == nil {
			p.Columns = append(p.Columns, Column{kit.Random(9), t})
		}
		return err
	})
}

func column(p *Project, id string) int {
	return slices.IndexFunc(p.Columns, func(c Column) bool { return c.ID == id })
}

func card(p *Project, id string) int {
	return slices.IndexFunc(p.Cards, func(c Card) bool { return c.ID == id })
}

func (a *app) patchColumn(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct{ Title string }
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	a.edit(w, r, uid, func(p *Project) error {
		i := column(p, r.PathValue("c"))
		if i < 0 {
			return errNotFound
		}
		t, err := title(in.Title)
		if err == nil {
			p.Columns[i].Title = t
		}
		return err
	})
}

func (a *app) delColumn(w http.ResponseWriter, r *http.Request, uid string) {
	a.edit(w, r, uid, func(p *Project) error {
		id := r.PathValue("c")
		i := column(p, id)
		if i < 0 {
			return errNotFound
		}
		p.Columns = slices.Delete(p.Columns, i, i+1)
		p.Cards = slices.DeleteFunc(p.Cards, func(c Card) bool { return c.ColumnID == id })
		return nil
	})
}

type cardInput struct {
	ColumnID    *string   `json:"column_id"`
	Title       *string   `json:"title"`
	Description *string   `json:"description"`
	Assignees   *[]string `json:"assignees"`
	Due         *string   `json:"due"`
	Labels      *[]string `json:"labels"`
	Position    *int      `json:"position"` // место внутри колонки
}

// apply переносит в карточку только переданные поля.
func apply(p *Project, c *Card, in cardInput) error {
	if in.Title != nil {
		t, err := title(*in.Title)
		if err != nil {
			return err
		}
		c.Title = t
	}
	if in.ColumnID != nil {
		if column(p, *in.ColumnID) < 0 {
			return errBad
		}
		c.ColumnID = *in.ColumnID
	}
	if in.Description != nil {
		if len(*in.Description) > 20000 {
			return errBad
		}
		c.Description = *in.Description
	}
	if in.Due != nil {
		if _, err := time.Parse("2006-01-02", *in.Due); *in.Due != "" && err != nil {
			return errBad
		}
		c.Due = *in.Due
	}
	if in.Assignees != nil {
		for _, u := range *in.Assignees {
			if p.Members[u] == "" {
				return errBad
			}
		}
		c.Assignees = *in.Assignees
	}
	if in.Labels != nil {
		if len(*in.Labels) > 10 {
			return errBad
		}
		c.Labels = *in.Labels
	}
	return nil
}

// place вставляет карточку на позицию pos внутри её колонки.
func place(p *Project, c Card, pos int) {
	n := 0
	for i, x := range p.Cards {
		if x.ColumnID != c.ColumnID {
			continue
		}
		if n == pos {
			p.Cards = slices.Insert(p.Cards, i, c)
			return
		}
		n++
	}
	p.Cards = append(p.Cards, c)
}

func (a *app) addCard(w http.ResponseWriter, r *http.Request, uid string) {
	var in cardInput
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	a.edit(w, r, uid, func(p *Project) error {
		if in.Title == nil || in.ColumnID == nil {
			return errBad
		}
		c := Card{ID: kit.Random(9), Assignees: []string{}, Labels: []string{}, Comments: []Comment{}, Files: []File{}}
		if err := apply(p, &c, in); err != nil {
			return err
		}
		p.Cards = append(p.Cards, c)
		return nil
	})
}

func (a *app) patchCard(w http.ResponseWriter, r *http.Request, uid string) {
	var in cardInput
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	a.edit(w, r, uid, func(p *Project) error {
		i := card(p, r.PathValue("k"))
		if i < 0 {
			return errNotFound
		}
		c := p.Cards[i]
		if err := apply(p, &c, in); err != nil {
			return err
		}
		if in.Position == nil && in.ColumnID == nil {
			p.Cards[i] = c
			return nil
		}
		p.Cards = slices.Delete(p.Cards, i, i+1)
		pos := len(p.Cards)
		if in.Position != nil {
			pos = *in.Position
		}
		place(p, c, pos)
		return nil
	})
}

func (a *app) delCard(w http.ResponseWriter, r *http.Request, uid string) {
	a.edit(w, r, uid, func(p *Project) error {
		i := card(p, r.PathValue("k"))
		if i < 0 {
			return errNotFound
		}
		p.Cards = slices.Delete(p.Cards, i, i+1)
		return nil
	})
}

func (a *app) comment(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct{ Text string }
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	a.edit(w, r, uid, func(p *Project) error {
		i := card(p, r.PathValue("k"))
		if i < 0 {
			return errNotFound
		}
		t := strings.TrimSpace(in.Text)
		if t == "" || len(t) > 4000 || len(p.Cards[i].Comments) >= 200 {
			return errBad
		}
		p.Cards[i].Comments = append(p.Cards[i].Comments, Comment{0, uid, t, time.Now().Unix()})
		return nil
	})
}

func (a *app) upload(w http.ResponseWriter, r *http.Request, uid string) {
	var in struct{ Name, Data string }
	if err := decode(r, &in); err != nil {
		reply(w, nil, err)
		return
	}
	raw, err := base64.StdEncoding.DecodeString(in.Data)
	if err != nil || len(raw) > maxFile || in.Name == "" || len(in.Name) > 200 {
		reply(w, nil, errBad)
		return
	}
	f := File{kit.Random(12), in.Name, len(raw)}
	p, err := a.update(r.PathValue("p"), uid, editor, func(p *Project) error {
		i := card(p, r.PathValue("k"))
		if i < 0 {
			return errNotFound
		}
		if len(p.Cards[i].Files) >= 5 {
			return errBad
		}
		return nil
	}, func(c *pg.Conn) error {
		_, err := c.Query(`INSERT INTO attachments (id, card_id, name, size, data) VALUES ($1,$2,$3,$4,decode($5,'base64'))`,
			f.ID, r.PathValue("k"), f.Name, f.Size, in.Data)
		return err
	})
	reply(w, p, err)
}

func (a *app) download(w http.ResponseWriter, r *http.Request, uid string) {
	p, err := a.view(r.PathValue("p"), uid)
	if err != nil {
		reply(w, nil, err)
		return
	}
	for _, c := range p.Cards {
		for _, f := range c.Files {
			if f.ID != r.PathValue("f") {
				continue
			}
			var raw []byte
			err := a.db.With(func(c *pg.Conn) error {
				rows, err := c.Query(`SELECT encode(data,'base64') FROM attachments WHERE id=$1`, f.ID)
				if err == nil && len(rows) == 1 {
					raw, err = base64.StdEncoding.DecodeString(rows[0][0]) // переводы строк пропускаются
				}
				return err
			})
			if err != nil || raw == nil {
				reply(w, nil, errNotFound)
				return
			}
			// только скачивание: загруженный HTML не должен открыться в нашем домене
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Write(raw)
			return
		}
	}
	reply(w, nil, errNotFound)
}

func main() {
	issuer := strings.TrimRight(kit.Env("APP_URL", "http://localhost:8080"), "/")
	db, err := pg.Open(kit.Env("DATABASE_URL", "postgres://taskup:taskup@localhost:5432/taskup"))
	if err != nil {
		log.Fatal(err)
	}
	// при запуске в Docker база может подниматься дольше сервиса
	for try := 0; ; try++ {
		if err = migrations.Up(db); err == nil {
			break
		}
		if try == 30 {
			log.Fatal("миграции: ", err)
		}
		log.Println("ожидание БД:", err)
		time.Sleep(time.Second)
	}
	a := &app{db: db, issuer: issuer,
		keys: &kit.JWKS{URL: kit.Env("AUTH_URL", "http://localhost:8081") + "/oauth2/jwks"}}
	m := http.NewServeMux()
	for pattern, h := range map[string]handler{
		"GET /projects": a.list, "POST /projects": a.create,
		"GET /projects/{p}": a.get, "PATCH /projects/{p}": a.rename, "DELETE /projects/{p}": a.remove,
		"POST /projects/{p}/members": a.setMember, "DELETE /projects/{p}/members/{u}": a.delMember,
		"POST /projects/{p}/columns": a.addColumn, "PATCH /projects/{p}/columns/{c}": a.patchColumn,
		"DELETE /projects/{p}/columns/{c}": a.delColumn,
		"POST /projects/{p}/cards":         a.addCard, "PATCH /projects/{p}/cards/{k}": a.patchCard,
		"DELETE /projects/{p}/cards/{k}":           a.delCard,
		"POST /projects/{p}/cards/{k}/comments":    a.comment,
		"POST /projects/{p}/cards/{k}/attachments": a.upload,
		"GET /projects/{p}/files/{f}":              a.download,
	} {
		m.HandleFunc(pattern, a.auth(h))
	}
	kit.Serve(kit.Env("LISTEN", ":8082"), m)
}
