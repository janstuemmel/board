package main

import (
	"bytes"
	"cmp"
	"crypto/subtle"
	"database/sql"
	"database/sql/driver"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
	"modernc.org/sqlite"
)

const (
	maxPhoto = 15 << 20
	maxThumb = 100 << 10
	maxName  = 30
	maxTitle = 150
	maxBody  = 20000
	maxQuery = 100

	postsPerPage   = 30
	previewAnswers = 4 // newest answers shown per post on the front page
)

const schema = `
CREATE TABLE IF NOT EXISTS images (
	id   INTEGER PRIMARY KEY AUTOINCREMENT,
	mime TEXT NOT NULL,
	data BLOB NOT NULL,
	thumb BLOB -- small JPEG made by the browser, may be missing
);
CREATE TABLE IF NOT EXISTS posts (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	title    TEXT NOT NULL,
	body     TEXT NOT NULL,
	author   TEXT NOT NULL,
	token    TEXT NOT NULL,
	pinned   INTEGER NOT NULL DEFAULT 0,
	image_id INTEGER REFERENCES images(id),
	created  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS answers (
	id       INTEGER PRIMARY KEY AUTOINCREMENT,
	post_id  INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
	body     TEXT NOT NULL,
	author   TEXT NOT NULL,
	token    TEXT NOT NULL,
	image_id INTEGER REFERENCES images(id),
	created  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS answers_post ON answers(post_id);
`

//go:embed web
var web embed.FS

// Raw HTML in markdown is dropped by goldmark unless explicitly enabled.
var md = goldmark.New(
	goldmark.WithExtensions(extension.GFM),
	goldmark.WithRendererOptions(html.WithHardWraps()),
)

var templates = template.Must(template.New("").Funcs(template.FuncMap{
	"markdown": func(s string) (template.HTML, error) {
		var buf bytes.Buffer
		err := md.Convert([]byte(s), &buf)
		return template.HTML(buf.String()), err
	},
	"when": func(unix int64) string { return formatWhen(time.Unix(unix, 0), time.Now()) },
	"full": func(unix int64) string { return time.Unix(unix, 0).Format("2006-01-02 15:04") },
}).ParseFS(web, "web/*.html"))

// formatWhen shows only as much of the date as needed to be unambiguous.
func formatWhen(t, now time.Time) string {
	switch {
	case now.Sub(t) < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	case t.Year() == now.Year():
		return t.Format("2 Jan 15:04")
	default:
		return t.Format("2 Jan 2006")
	}
}

type Post struct {
	ID      int64
	Title   string
	Body    string
	Author  string
	Pinned  bool
	ImageID int64 // 0 = no photo
	Created int64
	Answers []Answer // oldest first
}

// Older is the number of answers collapsed on the front page.
func (p Post) Older() int { return max(0, len(p.Answers)-previewAnswers) }

type Answer struct {
	ID      int64
	Body    string
	Author  string
	ImageID int64
	Created int64
}

type server struct {
	db    *sql.DB
	title string
	admin string // password, empty = no admins
	color string // accent colour, e.g. #2563eb
	hub   hub    // tells browsers about changes
}

// userError is an error whose message is meant to be shown to the user.
type userError struct {
	status int
	msg    string
}

func (e userError) Error() string { return e.msg }

func bad(format string, args ...any) error {
	return userError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

func init() {
	// SQLite's own lower() only knows ASCII, so it would not match "Ä" with "ä".
	sqlite.MustRegisterDeterministicScalarFunction("fold", 1,
		func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
			s, _ := args[0].(string)
			return strings.ToLower(s), nil
		})
}

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	dbPath := flag.String("db", "board.db", "database file")
	title := flag.String("title", cmp.Or(os.Getenv("TITLE"), "LAN Party"), "board title, also settable with $TITLE")
	flag.Parse()

	color, err := parseColor(cmp.Or(os.Getenv("COLOR"), "#2563eb"))
	if err != nil {
		log.Fatal(err)
	}

	db, err := openDB(*dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	log.Printf("listening on %s, database %s", *addr, *dbPath)
	srv := &http.Server{
		Addr:              *addr,
		Handler:           newHandler(&server{db: db, title: *title, admin: os.Getenv("ADMIN_PASSWORD"), color: color}),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Fatal(srv.ListenAndServe())
}

var hexColor = regexp.MustCompile(`^#?([0-9a-fA-F]{3}|[0-9a-fA-F]{6})$`)

func parseColor(s string) (string, error) {
	m := hexColor.FindStringSubmatch(s)
	if m == nil {
		return "", fmt.Errorf("COLOR must look like #2563eb, not %q", s)
	}
	return "#" + m[1], nil
}

func openDB(path string) (*sql.DB, error) {
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // avoids "database is locked"
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	// Databases from before thumbnails existed lack this column.
	var hasThumb bool
	err = db.QueryRow(`SELECT COUNT(*) > 0 FROM pragma_table_info('images') WHERE name = 'thumb'`).Scan(&hasThumb)
	if err == nil && !hasThumb {
		_, err = db.Exec(`ALTER TABLE images ADD COLUMN thumb BLOB`)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func newHandler(s *server) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", handle(s.index))
	mux.HandleFunc("GET /post/{id}", handle(s.showPost))
	mux.HandleFunc("GET /image/{id}", handle(s.showImage))
	mux.HandleFunc("GET /thumb/{id}", handle(s.showThumb))
	mux.HandleFunc("GET /events", s.events)
	mux.HandleFunc("POST /admin", handle(s.checkAdmin))
	mux.HandleFunc("POST /post", handle(s.createPost))
	mux.HandleFunc("POST /post/{id}/answer", handle(s.createAnswer))
	mux.HandleFunc("POST /post/{id}/pin", handle(s.pin))
	mux.HandleFunc("POST /post/{id}/edit", handle(s.editPost))
	mux.HandleFunc("POST /post/{id}/delete", handle(s.deletePost))
	mux.HandleFunc("POST /answer/{id}/edit", handle(s.editAnswer))
	mux.HandleFunc("POST /answer/{id}/delete", handle(s.deleteAnswer))
	for _, name := range []string{"style.css", "app.js", "events.js"} {
		mux.HandleFunc("GET /"+name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, web, "web/"+name)
		})
	}
	return http.NewCrossOriginProtection().Handler(mux)
}

// handle turns returned errors into plain-text responses.
func handle(f func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxPhoto+1<<20)
		err := f(w, r)
		var ue userError
		switch {
		case err == nil:
		case errors.As(err, &ue):
			http.Error(w, ue.msg, ue.status)
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "Not found.", http.StatusNotFound)
		default:
			log.Printf("%s %s: %v", r.Method, r.URL.Path, err)
			http.Error(w, "Something went wrong.", http.StatusInternalServerError)
		}
	}
}

// Pages

func (s *server) index(w http.ResponseWriter, r *http.Request) error {
	order := "id DESC"
	byAnswer := r.FormValue("sort") == "answer"
	if byAnswer {
		// Posts without answers count with their own date.
		order = "COALESCE((SELECT MAX(created) FROM answers WHERE post_id = posts.id), created) DESC, id DESC"
	}

	query := strings.TrimSpace(r.FormValue("q"))
	if q := []rune(query); len(q) > maxQuery {
		query = string(q[:maxQuery])
	}
	where, args := searchSQL(query)

	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM posts `+where, args...).Scan(&total); err != nil {
		return err
	}
	pages := max(1, (total+postsPerPage-1)/postsPerPage)
	page, _ := strconv.Atoi(r.FormValue("page")) // 0 if missing or invalid
	page = min(max(page, 1), pages)

	posts, err := s.posts(where+` ORDER BY `+order+` LIMIT ? OFFSET ?`, append(args, postsPerPage, (page-1)*postsPerPage)...)
	if err != nil {
		return err
	}
	// Pinned posts have their own section on the first page and are in the full list too.
	var pinned []Post
	if page == 1 && query == "" {
		if pinned, err = s.posts(`WHERE pinned ORDER BY id DESC`); err != nil {
			return err
		}
	}

	data := map[string]any{
		"Title": s.title, "Pinned": pinned, "Posts": posts, "ByAnswer": byAnswer,
		"Page": page, "Pages": pages, "Query": query, "Total": total,
		"PostURL": indexURL(query, false, 1), "AnswerURL": indexURL(query, true, 1),
	}
	if page > 1 {
		data["Prev"] = indexURL(query, byAnswer, page-1)
	}
	if page < pages {
		data["Next"] = indexURL(query, byAnswer, page+1)
	}
	return s.render(w, "index.html", data)
}

// searchSQL returns a condition for posts in which every word of the query
// appears: in the title, text or author of the post, or in one of its answers.
func searchSQL(query string) (where string, args []any) {
	var conditions []string
	for _, word := range strings.Fields(strings.ToLower(query)) {
		conditions = append(conditions, `(
			instr(fold(title), ?) OR instr(fold(body), ?) OR instr(fold(author), ?) OR EXISTS (
				SELECT 1 FROM answers WHERE post_id = posts.id
				AND (instr(fold(answers.body), ?) OR instr(fold(answers.author), ?))))`)
		args = append(args, word, word, word, word, word)
	}
	if conditions == nil {
		return "", nil
	}
	return "WHERE " + strings.Join(conditions, " AND "), args
}

func indexURL(query string, byAnswer bool, page int) string {
	q := url.Values{}
	if query != "" {
		q.Set("q", query)
	}
	if byAnswer {
		q.Set("sort", "answer")
	}
	if page > 1 {
		q.Set("page", strconv.Itoa(page))
	}
	if len(q) == 0 {
		return "/"
	}
	return "/?" + q.Encode()
}

// posts returns the posts selected by the given end of the query, with their answers.
func (s *server) posts(where string, args ...any) ([]Post, error) {
	rows, err := s.db.Query(`
		SELECT id, title, body, author, pinned, COALESCE(image_id, 0), created
		FROM posts `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var posts []Post
	for rows.Next() {
		var p Post
		if err := rows.Scan(&p.ID, &p.Title, &p.Body, &p.Author, &p.Pinned, &p.ImageID, &p.Created); err != nil {
			return nil, err
		}
		posts = append(posts, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // frees the only connection for the next queries
	for i := range posts {
		if posts[i].Answers, err = s.answers(posts[i].ID); err != nil {
			return nil, err
		}
	}
	return posts, nil
}

func (s *server) answers(postID int64) ([]Answer, error) {
	rows, err := s.db.Query(`
		SELECT id, body, author, COALESCE(image_id, 0), created
		FROM answers WHERE post_id = ? ORDER BY id`, postID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var answers []Answer
	for rows.Next() {
		var a Answer
		if err := rows.Scan(&a.ID, &a.Body, &a.Author, &a.ImageID, &a.Created); err != nil {
			return nil, err
		}
		answers = append(answers, a)
	}
	return answers, rows.Err()
}

func (s *server) showPost(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	posts, err := s.posts(`WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if len(posts) == 0 {
		return sql.ErrNoRows
	}
	p := posts[0]
	return s.render(w, "post.html", map[string]any{
		"Title": p.Title + " · " + s.title, "Post": p, "Answers": p.Answers,
	})
}

func (s *server) showImage(w http.ResponseWriter, r *http.Request) error {
	return s.serveImage(w, r, `SELECT mime, data FROM images WHERE id = ?`)
}

// showThumb falls back to the full photo if there is no thumbnail.
func (s *server) showThumb(w http.ResponseWriter, r *http.Request) error {
	return s.serveImage(w, r, `SELECT IIF(thumb IS NULL, mime, 'image/jpeg'), COALESCE(thumb, data) FROM images WHERE id = ?`)
}

func (s *server) serveImage(w http.ResponseWriter, r *http.Request, query string) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	var mime string
	var data []byte
	if err := s.db.QueryRow(query, id).Scan(&mime, &data); err != nil {
		return err
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	return nil
}

func (s *server) render(w http.ResponseWriter, name string, data map[string]any) error {
	data["Site"] = s.title
	data["Color"] = template.CSS(s.color) // checked in parseColor
	data["HasAdmin"] = s.admin != ""
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, name, data); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	buf.WriteTo(w)
	return nil
}

// Actions

func (s *server) createPost(w http.ResponseWriter, r *http.Request) error {
	in, err := readInput(r)
	if err != nil {
		return err
	}
	title, err := readTitle(r)
	if err != nil {
		return err
	}
	return s.create(w, in, event{Kind: "post"}, `INSERT INTO posts (image_id, body, author, token, created, title) VALUES (?, ?, ?, ?, ?, ?)`, title)
}

func (s *server) createAnswer(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := readInput(r)
	if err != nil {
		return err
	}
	var exists int
	if err := s.db.QueryRow(`SELECT 1 FROM posts WHERE id = ?`, id).Scan(&exists); err != nil {
		return err
	}
	return s.create(w, in, event{Kind: "answer", Post: id}, `INSERT INTO answers (image_id, body, author, token, created, post_id) VALUES (?, ?, ?, ?, ?, ?)`, id)
}

// create stores the photo and the post or answer, announces it with e, and
// replies with the new id.
func (s *server) create(w http.ResponseWriter, in input, e event, insert string, last any) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var imageID any
	if in.photo != nil {
		res, err := tx.Exec(`INSERT INTO images (mime, data, thumb) VALUES (?, ?, ?)`, in.mime, in.photo, in.thumb)
		if err != nil {
			return err
		}
		if imageID, err = res.LastInsertId(); err != nil {
			return err
		}
	}
	res, err := tx.Exec(insert, imageID, in.body, in.name, in.token, time.Now().Unix(), last)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	e.ID, e.Author = id, in.name
	s.hub.send(e)
	w.Header().Set("Content-Type", "application/json")
	return json.NewEncoder(w).Encode(map[string]int64{"id": id})
}

func (s *server) pin(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE posts SET pinned = ? WHERE id = ?`, r.FormValue("pinned") == "1", id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return sql.ErrNoRows
	}
	s.hub.send(event{Kind: "change"})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *server) editPost(w http.ResponseWriter, r *http.Request) error {
	title, err := readTitle(r)
	if err != nil {
		return err
	}
	return s.edit(w, r, "posts", `UPDATE posts SET body = ?, title = ? WHERE id = ?`, title)
}

func (s *server) editAnswer(w http.ResponseWriter, r *http.Request) error {
	return s.edit(w, r, "answers", `UPDATE answers SET body = ? WHERE id = ?`)
}

// edit changes the text of a row of table; a photo stays as it is.
// The arguments of update are the text, then extra, then the id.
func (s *server) edit(w http.ResponseWriter, r *http.Request, table, update string, extra ...any) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	body, err := readBody(r)
	if err != nil {
		return err
	}
	var token string
	var hasPhoto bool
	err = s.db.QueryRow(`SELECT token, image_id IS NOT NULL FROM `+table+` WHERE id = ?`, id).Scan(&token, &hasPhoto)
	if err != nil {
		return err
	}
	if !s.mayChange(r, token) {
		return userError{http.StatusForbidden, "You can only edit what you wrote yourself."}
	}
	if body == "" && !hasPhoto {
		return bad("Please write something.")
	}
	args := append([]any{body}, extra...)
	if _, err := s.db.Exec(update, append(args, id)...); err != nil {
		return err
	}
	s.hub.send(event{Kind: "change"})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// mayChange reports whether the request comes from an admin or carries the
// token the row was created with.
func (s *server) mayChange(r *http.Request, token string) bool {
	return s.isAdmin(r) || same(token, r.FormValue("token"))
}

func (s *server) isAdmin(r *http.Request) bool {
	return s.admin != "" && same(s.admin, r.FormValue("admin"))
}

func same(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// checkAdmin lets the name dialog tell whether the admin password is right.
func (s *server) checkAdmin(w http.ResponseWriter, r *http.Request) error {
	if !s.isAdmin(r) {
		return userError{http.StatusForbidden, "Wrong admin password."}
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *server) deletePost(w http.ResponseWriter, r *http.Request) error {
	return s.delete(w, r, "posts",
		`SELECT image_id FROM posts WHERE id = ?1 AND image_id IS NOT NULL
		 UNION SELECT image_id FROM answers WHERE post_id = ?1 AND image_id IS NOT NULL`)
}

func (s *server) deleteAnswer(w http.ResponseWriter, r *http.Request) error {
	return s.delete(w, r, "answers",
		`SELECT image_id FROM answers WHERE id = ?1 AND image_id IS NOT NULL`)
}

// delete removes a row of table together with the photos selected by imageQuery.
func (s *server) delete(w http.ResponseWriter, r *http.Request, table, imageQuery string) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var token string
	if err := tx.QueryRow(`SELECT token FROM `+table+` WHERE id = ?`, id).Scan(&token); err != nil {
		return err
	}
	if !s.mayChange(r, token) {
		return userError{http.StatusForbidden, "You can only delete what you wrote yourself."}
	}
	images, err := queryIDs(tx, imageQuery, id)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM `+table+` WHERE id = ?`, id); err != nil {
		return err
	}
	for _, image := range images {
		if _, err := tx.Exec(`DELETE FROM images WHERE id = ?`, image); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.hub.send(event{Kind: "change"})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func queryIDs(tx *sql.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Input

type input struct {
	name, token, body, mime string
	photo, thumb            []byte // nil = none
}

// readInput reads and checks the fields shared by posts and answers.
func readInput(r *http.Request) (input, error) {
	var in input
	tooBig := userError{http.StatusRequestEntityTooLarge, fmt.Sprintf("The photo is too big (max %d MB).", maxPhoto>>20)}

	if err := r.ParseMultipartForm(maxPhoto); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return in, tooBig
		}
		return in, bad("Could not read the form.")
	}
	defer r.MultipartForm.RemoveAll()

	in.name = strings.TrimSpace(r.FormValue("name"))
	in.token = r.FormValue("token")
	switch {
	case in.name == "":
		return in, bad("Please choose a name first.")
	case utf8.RuneCountInString(in.name) > maxName:
		return in, bad("The name is too long (max %d characters).", maxName)
	case len(in.token) < 16 || len(in.token) > 128:
		return in, bad("Invalid token, please reload the page.")
	}
	var err error
	if in.body, err = readBody(r); err != nil {
		return in, err
	}

	file, header, err := r.FormFile("photo")
	if err != nil && !errors.Is(err, http.ErrMissingFile) {
		return in, bad("Could not read the photo.")
	}
	if err == nil {
		defer file.Close()
		if header.Size > maxPhoto {
			return in, tooBig
		}
		// Browsers send an empty file when none is selected.
		if header.Size > 0 {
			if in.photo, err = io.ReadAll(file); err != nil {
				return in, err
			}
			in.mime = http.DetectContentType(in.photo)
			switch in.mime {
			case "image/jpeg", "image/png", "image/gif", "image/webp":
			default:
				return in, bad("Only JPEG, PNG, GIF and WebP photos are supported.")
			}
		}
	}
	if in.photo != nil {
		if in.thumb, err = readThumb(r); err != nil {
			return in, err
		}
	}
	if in.body == "" && in.photo == nil {
		return in, bad("Please write something or add a photo.")
	}
	return in, nil
}

func readTitle(r *http.Request) (string, error) {
	title := strings.TrimSpace(r.FormValue("title"))
	if title == "" {
		return "", bad("Please enter a title.")
	}
	if utf8.RuneCountInString(title) > maxTitle {
		return "", bad("The title is too long (max %d characters).", maxTitle)
	}
	return title, nil
}

func readBody(r *http.Request) (string, error) {
	body := strings.TrimSpace(r.FormValue("body"))
	if utf8.RuneCountInString(body) > maxBody {
		return "", bad("The text is too long (max %d characters).", maxBody)
	}
	return body, nil
}

func readThumb(r *http.Request) ([]byte, error) {
	file, header, err := r.FormFile("thumb")
	if errors.Is(err, http.ErrMissingFile) {
		return nil, nil
	}
	if err != nil {
		return nil, bad("Could not read the thumbnail.")
	}
	defer file.Close()
	if header.Size > maxThumb {
		return nil, bad("The thumbnail is too big.")
	}
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	if http.DetectContentType(data) != "image/jpeg" {
		return nil, bad("The thumbnail must be a JPEG.")
	}
	return data, nil
}

func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, sql.ErrNoRows
	}
	return id, nil
}
