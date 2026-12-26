package main

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	alice = "alice-secret-token"
	bob   = "bob-secret-token-1"
	png   = "\x89PNG\r\n\x1a\n rest of the picture"
)

type board struct {
	*testing.T
	h  http.Handler
	db *sql.DB
}

func newBoard(t *testing.T) board {
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return board{t, newHandler(&server{db: db, title: "Test"}), db}
}

func (b board) get(path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	return w
}

// post sends key/value pairs as a form and checks the response status.
func (b board) post(status int, path, photo string, kv ...string) *httptest.ResponseRecorder {
	b.Helper()
	var buf bytes.Buffer
	form := multipart.NewWriter(&buf)
	for i := 0; i < len(kv); i += 2 {
		form.WriteField(kv[i], kv[i+1])
	}
	if photo != "" {
		f, _ := form.CreateFormFile("photo", "photo.png")
		f.Write([]byte(photo))
	}
	form.Close()
	r := httptest.NewRequest("POST", path, &buf)
	r.Header.Set("Content-Type", form.FormDataContentType())
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	if w.Code != status {
		b.Fatalf("POST %s: got %d %q, want %d", path, w.Code, w.Body, status)
	}
	return w
}

func (b board) create(path, photo string, kv ...string) int64 {
	b.Helper()
	w := b.post(200, path, photo, append(kv, "name", "Alice", "token", alice)...)
	var out struct{ ID int64 }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.ID == 0 {
		b.Fatalf("bad response %q: %v", w.Body, err)
	}
	return out.ID
}

func (b board) count(table string) (n int) {
	b.Helper()
	if err := b.db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		b.Fatal(err)
	}
	return n
}

func TestPostAndAnswer(t *testing.T) {
	b := newBoard(t)
	id := b.create("/post", "", "title", "Server <IPs>", "body", "**bold** <script>alert(1)</script> [x](javascript:alert(1))")
	path := fmt.Sprintf("/post/%d", id)
	b.create(path+"/answer", "", "body", "my answer")

	page := b.get(path).Body.String()
	for _, want := range []string{"Server &lt;IPs&gt;", "<strong>bold</strong>", "my answer", "Alice"} {
		if !strings.Contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	for _, evil := range []string{"<script>alert", `href="javascript:`, alice} {
		if strings.Contains(page, evil) {
			t.Errorf("page contains %q", evil)
		}
	}
	if list := b.get("/").Body.String(); !strings.Contains(list, "my answer") {
		t.Error("list is missing the answer")
	}
}

func TestPinnedFirst(t *testing.T) {
	b := newBoard(t)
	old := b.create("/post", "", "title", "old post", "body", "x")
	b.create("/post", "", "title", "new post", "body", "x")
	oldFirst := func() bool {
		page := b.get("/").Body.String()
		return strings.Index(page, "old post") < strings.Index(page, "new post")
	}
	if oldFirst() {
		t.Error("newest post should be first")
	}
	pin := fmt.Sprintf("/post/%d/pin", old)
	b.post(204, pin, "", "pinned", "1")
	if !oldFirst() {
		t.Error("pinned post should be first")
	}
	page := b.get("/").Body.String()
	if n := strings.Count(page, ">old post</a>"); n != 2 {
		t.Errorf("pinned post is shown %d times, want 2", n)
	}
	if strings.LastIndex(page, "old post") < strings.Index(page, "new post") {
		t.Error("pinned post should keep its place in the full list")
	}
	b.post(204, pin, "", "pinned", "0")
	if oldFirst() {
		t.Error("unpinned post should not be first")
	}
	if page := b.get("/").Body.String(); !strings.Contains(page, `aria-label="Pinned"></section>`) {
		t.Error("the pinned section should only be shown when something is pinned")
	}
}

func TestDelete(t *testing.T) {
	b := newBoard(t)
	id := b.create("/post", png, "title", "photo")
	path := fmt.Sprintf("/post/%d", id)
	first := b.create(path+"/answer", png)
	b.create(path+"/answer", png)

	img := b.get("/image/1")
	if img.Code != 200 || img.Body.String() != png || img.Header().Get("Content-Type") != "image/png" {
		t.Errorf("bad image response: %d %v", img.Code, img.Header())
	}

	answer := fmt.Sprintf("/answer/%d/delete", first)
	b.post(403, answer, "", "token", bob)
	b.post(403, path+"/delete", "", "token", bob)
	b.post(403, path+"/delete", "")
	if p, a, i := b.count("posts"), b.count("answers"), b.count("images"); p != 1 || a != 2 || i != 3 {
		t.Fatalf("rejected delete changed data: %d %d %d", p, a, i)
	}

	b.post(204, answer, "", "token", alice)
	if a, i := b.count("answers"), b.count("images"); a != 1 || i != 2 {
		t.Errorf("after answer delete: %d answers, %d images", a, i)
	}
	b.post(204, path+"/delete", "", "token", alice)
	if p, a, i := b.count("posts"), b.count("answers"), b.count("images"); p+a+i != 0 {
		t.Errorf("leftovers after post delete: %d %d %d", p, a, i)
	}
	if code := b.get(path).Code; code != 404 {
		t.Errorf("deleted post: got %d", code)
	}
}

func TestRejected(t *testing.T) {
	b := newBoard(t)
	user := []string{"name", "Alice", "token", alice}
	with := func(kv ...string) []string { return append(kv, user...) }

	b.post(400, "/post", "<html>not a photo</html>", with("title", "x")...)
	b.post(400, "/post", "", with("title", "no content")...)
	b.post(400, "/post", "", with("body", "no title")...)
	b.post(400, "/post", "", "title", "x", "body", "no name", "token", alice)
	b.post(413, "/post", png+strings.Repeat("x", maxPhoto), with("title", "x")...)
	b.post(413, "/post", png+strings.Repeat("x", 2*maxPhoto), with("title", "x")...)
	b.post(404, "/post/99/answer", "", with("body", "x")...)
	b.post(404, "/post/99/pin", "", "pinned", "1")
	if b.count("posts")+b.count("images") != 0 {
		t.Error("rejected input was stored")
	}
}

func TestFrontPagePreview(t *testing.T) {
	b := newBoard(t)
	id := b.create("/post", "", "title", "x", "body", "# Rules\n\n**be** nice\n<script>alert(1)</script>\n\n```\nconnect me\n```\n")
	path := fmt.Sprintf("/post/%d/answer", id)
	for i := range 6 {
		b.create(path, "", "body", fmt.Sprintf("reply *%d*", i))
	}
	page := b.get("/").Body.String()
	for _, want := range []string{"<h1>Rules</h1>", "<strong>be</strong> nice", "connect me", "reply <em>0</em>", "reply <em>5</em>", "Show 2 more"} {
		if !strings.Contains(page, want) {
			t.Errorf("front page is missing %q", want)
		}
	}
	for _, no := range []string{"<script>alert"} {
		if strings.Contains(page, no) {
			t.Errorf("front page contains %q", no)
		}
	}
	if n := strings.Count(page, `class="older" hidden`); n != 2 {
		t.Errorf("%d answers are collapsed, want 2", n)
	}
	if strings.Index(page, "reply <em>2") > strings.Index(page, "reply <em>4") {
		t.Error("answers should be oldest first")
	}
}

func TestThumb(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// A database from before thumbnails existed.
	if _, err := old.Exec(`CREATE TABLE images (id INTEGER PRIMARY KEY AUTOINCREMENT, mime TEXT NOT NULL, data BLOB NOT NULL);
		INSERT INTO images (mime, data) VALUES ('image/png', 'old photo')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	for range 2 { // opening twice must not migrate twice
		db, err := openDB(path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		b := board{t, newHandler(&server{db: db, title: "Test"}), db}
		if w := b.get("/thumb/1"); w.Body.String() != "old photo" || w.Header().Get("Content-Type") != "image/png" {
			t.Errorf("fallback: got %q %v", w.Body, w.Header())
		}
		if _, err := db.Exec(`UPDATE images SET thumb = 'small' WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
		if w := b.get("/thumb/1"); w.Body.String() != "small" || w.Header().Get("Content-Type") != "image/jpeg" {
			t.Errorf("thumb: got %q %v", w.Body, w.Header())
		}
		if _, err := db.Exec(`UPDATE images SET thumb = NULL WHERE id = 1`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFormatWhen(t *testing.T) {
	now := time.Date(2027, 1, 20, 12, 0, 0, 0, time.Local)
	for _, c := range []struct {
		then time.Time
		want string
	}{
		{now, "Wed 12:00"},
		{now.AddDate(0, 0, -5), "Fri 12:00"},
		{now.AddDate(0, 0, -7), "13 Jan 12:00"},
		{now.AddDate(0, 0, -26), "25 Dec 2026"},
		{now.AddDate(-1, 0, 0), "20 Jan 2026"},
	} {
		if got := formatWhen(c.then, now); got != c.want {
			t.Errorf("%v: got %q, want %q", c.then, got, c.want)
		}
	}
}

func TestSort(t *testing.T) {
	b := newBoard(t)
	for i, title := range []string{"post-a", "post-b", "post-c", "post-d"} {
		id := b.create("/post", "", "title", title, "body", "x")
		if _, err := b.db.Exec(`UPDATE posts SET created = ? WHERE id = ?`, 100*(i+1), id); err != nil {
			t.Fatal(err)
		}
	}
	// a: newest answer at 350, b: at 500, c (300) and d (400): none
	for _, a := range [][2]int{{2, 500}, {1, 350}, {2, 210}} {
		id := b.create(fmt.Sprintf("/post/%d/answer", a[0]), "", "body", "x")
		if _, err := b.db.Exec(`UPDATE answers SET created = ? WHERE id = ?`, a[1], id); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]string{
		"/":             "dcba",
		"/?sort=answer": "bdac",
		"/?sort=bogus;": "dcba",
	} {
		var got string
		for _, part := range strings.Split(b.get(path).Body.String(), ">post-")[1:] {
			got += part[:1]
		}
		if got != want {
			t.Errorf("%s: got order %s, want %s", path, got, want)
		}
	}
}

func TestPagination(t *testing.T) {
	b := newBoard(t)
	first := b.create("/post", "", "title", "number-1", "body", "x")
	b.post(204, fmt.Sprintf("/post/%d/pin", first), "", "pinned", "1")
	for i := 2; i <= postsPerPage; i++ {
		b.create("/post", "", "title", fmt.Sprintf("number-%d", i), "body", "x")
	}
	if strings.Contains(b.get("/").Body.String(), "Page 1") {
		t.Error("a single page needs no page links")
	}
	b.create("/post", "", "title", fmt.Sprintf("number-%d", postsPerPage+1), "body", "x")

	for _, c := range []struct {
		path         string
		posts        int
		has, missing []string
	}{
		// 30 posts and the pinned one
		{"/", postsPerPage + 1, []string{"Page 1 of 2", ">number-1<", ">number-31<", `href="/?page=2"`}, []string{"Previous"}},
		{"/?page=2", 1, []string{"Page 2 of 2", ">number-1<", `href="/" rel="prev"`, `aria-label="Pinned"></section>`}, []string{"Next"}},
		{"/?page=99", 1, []string{"Page 2 of 2"}, nil},
		{"/?page=-1", postsPerPage + 1, []string{"Page 1 of 2"}, nil},
		{"/?page=x", postsPerPage + 1, []string{"Page 1 of 2"}, nil},
		{"/?sort=answer", postsPerPage + 1, []string{`href="/?page=2&amp;sort=answer"`}, nil},
		{"/?sort=answer&page=2", 1, []string{`href="/?sort=answer" rel="prev"`}, nil},
	} {
		page := b.get(c.path).Body.String()
		if n := strings.Count(page, ">number-"); n != c.posts {
			t.Errorf("%s: got %d posts, want %d", c.path, n, c.posts)
		}
		for _, s := range c.has {
			if !strings.Contains(page, s) {
				t.Errorf("%s: missing %q", c.path, s)
			}
		}
		for _, s := range c.missing {
			if strings.Contains(page, s) {
				t.Errorf("%s: should not contain %q", c.path, s)
			}
		}
	}
}

func TestEditAnswer(t *testing.T) {
	b := newBoard(t)
	post := fmt.Sprintf("/post/%d", b.create("/post", "", "title", "x", "body", "x"))
	edit := fmt.Sprintf("/answer/%d/edit", b.create(post+"/answer", "", "body", "before"))
	photo := fmt.Sprintf("/answer/%d/edit", b.create(post+"/answer", png, "body", "caption"))

	b.post(403, edit, "", "body", "hacked", "token", bob)
	b.post(403, edit, "", "body", "hacked")
	b.post(400, edit, "", "body", " ", "token", alice)
	b.post(400, edit, "", "body", strings.Repeat("x", maxBody+1), "token", alice)
	b.post(404, "/answer/99/edit", "", "body", "x", "token", alice)
	if page := b.get(post).Body.String(); !strings.Contains(page, "<p>before</p>") || strings.Contains(page, "hacked") {
		t.Error("a rejected edit changed the answer")
	}

	b.post(204, edit, "", "body", "**after** </textarea><script>alert(1)</script>", "token", alice)
	b.post(204, photo, "", "body", "", "token", alice) // a photo alone is fine
	page := b.get(post).Body.String()
	if !strings.Contains(page, "<strong>after</strong>") || strings.Contains(page, "before") || strings.Contains(page, "caption") {
		t.Error("the edits are not shown")
	}
	if strings.Contains(page, "<script>alert") {
		t.Error("the edit form does not escape the text")
	}
	if b.count("images") != 1 || b.count("answers") != 2 {
		t.Error("editing changed photos or the number of answers")
	}
}

func TestEditPost(t *testing.T) {
	b := newBoard(t)
	id := b.create("/post", "", "title", "old title", "body", "old text")
	path := fmt.Sprintf("/post/%d", id)
	b.create(path+"/answer", "", "body", "an answer")
	b.post(204, path+"/pin", "", "pinned", "1")
	edit := path + "/edit"

	b.post(403, edit, "", "title", "hacked", "body", "hacked", "token", bob)
	b.post(400, edit, "", "title", " ", "body", "x", "token", alice)
	b.post(400, edit, "", "title", "x", "body", "", "token", alice)
	b.post(404, "/post/99/edit", "", "title", "x", "body", "x", "token", alice)
	if page := b.get(path).Body.String(); !strings.Contains(page, ">old title</h1>") || !strings.Contains(page, "<p>old text</p>") {
		t.Error("a rejected edit changed the post")
	}

	b.post(204, edit, "", "title", `new "title"`, "body", "new *text*", "token", alice)
	page := b.get(path).Body.String()
	for _, want := range []string{">new &#34;title&#34;</h1>", `value="new &#34;title&#34;"`, "new <em>text</em>", "an answer", `title="Pinned"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page is missing %q", want)
		}
	}
	if !strings.Contains(b.get("/").Body.String(), `value="new &#34;title&#34;"`) {
		t.Error("the edit form is missing on the front page")
	}
	if strings.Contains(page, "old t") {
		t.Error("the old text is still shown")
	}
}

func TestSearch(t *testing.T) {
	b := newBoard(t)
	b.create("/post", "", "title", "Pizza", "body", "Wer hat Lust auf ÄPFEL?")
	id := b.create("/post", "", "title", "Server", "body", "100% uptime, max_players=8")
	b.create(fmt.Sprintf("/post/%d/answer", id), "", "body", "bring pizza to the **server** room")
	b.create("/post", "", "title", "Cable", "body", "it's \"broken\"")
	b.post(204, fmt.Sprintf("/post/%d/pin", id), "", "pinned", "1")

	for _, c := range []struct {
		query string
		want  string // titles in order
	}{
		{"pizza", "Server Pizza"}, // also in an answer
		{"PIZ", "Server Pizza"},
		{"äpfel", "Pizza"},
		{"pizza room", "Server"},
		{"pizza cable", ""},
		{"alice", "Cable Server Pizza"},
		{"%", "Server"},
		{"max_p", "Server"},
		{"m_x", ""},
		{`it's "broken"`, "Cable"},
		{"') OR 1=1 --", ""},
		{"  ", "Server Cable Server Pizza"}, // no search: pinned section and all posts
	} {
		page := b.get("/?q=" + url.QueryEscape(c.query)).Body.String()
		var got []string
		for _, part := range strings.Split(page, `<a class="title"`)[1:] {
			part = part[strings.Index(part, ">")+1:]
			got = append(got, part[:strings.Index(part, "<")])
		}
		if s := strings.Join(got, " "); s != c.want {
			t.Errorf("%q: got %q, want %q", c.query, s, c.want)
		}
	}
	if page := b.get("/?q=%22%3E%3Cscript%3Ealert(1)").Body.String(); strings.Contains(page, "<script>alert") {
		t.Error("the search field does not escape the query")
	}

	for range postsPerPage {
		b.create("/post", "", "title", "many & more", "body", "x")
	}
	b.create("/post", "", "title", "many & more", "body", "x")
	page := html.UnescapeString(b.get("/?q=many+%26&sort=answer").Body.String())
	for _, want := range []string{"31 found", "Page 1 of 2", `href="/?page=2&q=many+%26&sort=answer"`, `href="/?q=many+%26"`} {
		if !strings.Contains(page, want) {
			t.Errorf("results are missing %q", want)
		}
	}
}

func TestAdmin(t *testing.T) {
	b := newBoard(t)
	post := fmt.Sprintf("/post/%d", b.create("/post", "", "title", "x", "body", "x"))
	answer := fmt.Sprintf("/answer/%d", b.create(post+"/answer", "", "body", "x"))

	// Without a password nobody is admin, not even with an empty one.
	b.post(403, "/admin", "", "admin", "")
	b.post(403, post+"/delete", "", "admin", "", "token", bob)
	if strings.Contains(b.get("/").Body.String(), "admin-input") {
		t.Error("the password field is shown without a password")
	}

	b.h = newHandler(&server{db: b.db, title: "Test", admin: "secret"})
	if !strings.Contains(b.get("/").Body.String(), "admin-input") {
		t.Error("the password field is missing")
	}
	b.post(204, "/admin", "", "admin", "secret")
	for _, wrong := range []string{"", "Secret", "secret "} {
		b.post(403, "/admin", "", "admin", wrong)
		b.post(403, answer+"/edit", "", "body", "y", "admin", wrong, "token", bob)
		b.post(403, post+"/delete", "", "admin", wrong, "token", bob)
	}
	b.post(204, answer+"/edit", "", "body", "by admin", "admin", "secret", "token", bob)
	b.post(204, post+"/edit", "", "title", "admin title", "body", "x", "admin", "secret", "token", bob)
	if page := b.get(post).Body.String(); !strings.Contains(page, "<p>by admin</p>") || !strings.Contains(page, ">admin title</h1>") {
		t.Error("the edits of the admin are not shown")
	}
	b.post(204, answer+"/delete", "", "admin", "secret", "token", bob)
	b.post(204, post+"/delete", "", "admin", "secret", "token", bob)
	if b.count("posts")+b.count("answers") != 0 {
		t.Error("the admin could not delete everything")
	}
}

func TestColor(t *testing.T) {
	for in, want := range map[string]string{
		"#2563eb": "#2563eb", "2563EB": "#2563EB", "#f80": "#f80",
		"": "", "blue": "", "#12345": "", "#fff;} body{": "", "#2563eb\n": "",
	} {
		if got, err := parseColor(in); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	b := newBoard(t)
	b.h = newHandler(&server{db: b.db, title: "Test", color: "#2563eb"})
	if !strings.Contains(b.get("/").Body.String(), "--color: #2563eb;") {
		t.Error("the page does not set the colour")
	}
}

func TestEvents(t *testing.T) {
	b := newBoard(t)
	srv := httptest.NewServer(b.h)
	defer srv.Close()
	client := http.Client{Timeout: 10 * time.Second}
	res, err := client.Get(srv.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type %q", ct)
	}
	lines := bufio.NewScanner(res.Body)
	expect := func(want string) {
		t.Helper()
		for lines.Scan() {
			if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				if data != want {
					t.Errorf("got %s, want %s", data, want)
				}
				return
			}
		}
		t.Fatalf("stream ended, want %s: %v", want, lines.Err())
	}

	b.create("/post", "", "title", "x", "body", "x")
	expect(`{"kind":"post","id":1,"author":"Alice"}`)
	b.create("/post/1/answer", "", "body", "x")
	expect(`{"kind":"answer","id":1,"post":1,"author":"Alice"}`)
	b.post(403, "/post/1/delete", "", "token", bob) // rejected: no event
	b.post(204, "/post/1/pin", "", "pinned", "1")
	expect(`{"kind":"change"}`)
	b.post(204, "/answer/1/edit", "", "body", "y", "token", alice)
	expect(`{"kind":"change"}`)
	b.post(204, "/post/1/delete", "", "token", alice)
	expect(`{"kind":"change"}`)
}
