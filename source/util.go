package main

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const userAgent = "Pechka/1.0 (local Minecraft server launcher)"

// Адреса сервисов. Переменная PECHKA_MIRROR подменяет их одним хостом — нужна только для тестов.
func svc(host, path string) string {
	if m := os.Getenv("PECHKA_MIRROR"); m != "" {
		return m + "/" + host + path
	}
	return "https://" + host + path
}

var httpc = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	DialContext:           (&net.Dialer{Timeout: 15 * time.Second}).DialContext,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 40 * time.Second,
}}

type httpError struct {
	code int
	url  string
}

func (e httpError) Error() string {
	return fmt.Sprintf("сайт ответил %d: %s", e.code, e.url)
}

func isNotFound(err error) bool {
	var h httpError
	return errors.As(err, &h) && (h.code == 404 || h.code == 400)
}

func get(url string) (*http.Response, error) {
	var last error
	for i := 0; i < 3; i++ {
		if i > 0 {
			time.Sleep(time.Duration(i) * 1500 * time.Millisecond)
		}
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", userAgent)
		r, err := httpc.Do(req)
		if err != nil {
			last = fmt.Errorf("нет связи с %s: %w", req.URL.Host, err)
			continue
		}
		if r.StatusCode == 200 {
			return r, nil
		}
		r.Body.Close()
		last = httpError{r.StatusCode, url}
		if r.StatusCode < 500 && r.StatusCode != 429 {
			return nil, last
		}
	}
	return nil, last
}

func getJSON(url string, v any) error {
	r, err := get(url)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 64<<20)).Decode(v)
}

// download качает файл во временный и переименовывает, только если всё сошлось.
func download(url, dst, wantSHA1 string, progress func(done, total int64)) error {
	var last error
	for i := 0; i < 3; i++ {
		last = downloadOnce(url, dst, wantSHA1, progress)
		if last == nil || isNotFound(last) {
			return last
		}
		time.Sleep(time.Second)
	}
	return last
}

func downloadOnce(url, dst, wantSHA1 string, progress func(done, total int64)) error {
	r, err := get(url)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha1.New()
	buf := make([]byte, 128<<10)
	var done int64
	for {
		n, e := r.Body.Read(buf)
		if n > 0 {
			if _, err = f.Write(buf[:n]); err != nil {
				break
			}
			h.Write(buf[:n])
			done += int64(n)
			if progress != nil {
				progress(done, r.ContentLength)
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			err = e
			break
		}
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil && r.ContentLength > 0 && done != r.ContentLength {
		err = errors.New("файл скачался не полностью")
	}
	if err == nil && wantSHA1 != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantSHA1) {
		err = errors.New("скачанный файл повреждён (не сошлась контрольная сумма)")
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	os.Remove(dst)
	return os.Rename(tmp, dst)
}

// unzip распаковывает архив. strip убирает первую папку, prefix берёт только её содержимое.
func unzip(src, dst, prefix string, strip bool) error {
	z, err := zip.OpenReader(src)
	if err != nil {
		return err
	}
	defer z.Close()
	root, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	for _, f := range z.File {
		name := strings.ReplaceAll(f.Name, "\\", "/")
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		name = strings.TrimPrefix(name, prefix)
		if strip {
			_, rest, ok := strings.Cut(name, "/")
			if !ok {
				continue
			}
			name = rest
		}
		if name == "" {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(strings.TrimSuffix(name, "/"))) {
			return fmt.Errorf("подозрительный путь в архиве: %s", f.Name)
		}
		out := filepath.Join(root, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(out, 0o755); err != nil {
				return err
			}
			continue
		}
		if !f.Mode().IsRegular() {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := extract(f, out); err != nil {
			return err
		}
	}
	return nil
}

func extract(f *zip.File, out string) error {
	r, err := f.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	w, err := os.OpenFile(out, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	if e := w.Close(); err == nil {
		err = e
	}
	return err
}

// zipDir кладёт содержимое папки в архив под именем base/.
func zipDir(zw *zip.Writer, dir, base string) error {
	return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() || d.Name() == "session.lock" {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		return addFile(zw, p, base+"/"+filepath.ToSlash(rel), zip.Deflate)
	})
}

func addFile(zw *zip.Writer, path, name string, method uint16) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := &zip.FileHeader{Name: name, Method: method}
	h.Modified = time.Now()
	w, err := zw.CreateHeader(h)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, f)
	return err
}

func writeJSONFile(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

var numRe = regexp.MustCompile(`\d+`)

// cmpVer сравнивает версии по числам: 1.9 < 1.20.1 < 26.1.
func cmpVer(a, b string) int {
	x, y := numRe.FindAllString(a, -1), numRe.FindAllString(b, -1)
	for i := 0; i < len(x) || i < len(y); i++ {
		var m, n int
		if i < len(x) {
			m, _ = strconv.Atoi(x[i])
		}
		if i < len(y) {
			n, _ = strconv.Atoi(y[i])
		}
		if m != n {
			if m < n {
				return -1
			}
			return 1
		}
	}
	return 0
}

func freePort() int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 25599
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}
