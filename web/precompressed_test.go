package web

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// The styles and scripts are sent compressed once and for all to the browsers that accept it,
// with the same tag of the build; the others get them as they are.
func TestStaticFilesArePrecompressed(t *testing.T) {
	css := []byte(strings.Repeat("body{color:red}\n", 200))
	files := fstest.MapFS{
		"web.css":   {Data: css},
		"tiny.json": {Data: []byte("{}")},
		"logo.png":  {Data: []byte("not text")},
	}
	handler := withCompression(cached(precompressed(files, http.FileServer(http.FS(files)))))
	get := func(path string, gzipped bool, tag string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", path, nil)
		if gzipped {
			request.Header.Set("Accept-Encoding", "gzip, deflate")
		}
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	for i := 0; i < 2; i++ {
		response := get("/web.css", true, "")
		if response.Code != http.StatusOK || response.Header().Get("Content-Encoding") != "gzip" ||
			!strings.HasPrefix(response.Header().Get("Content-Type"), "text/css") || response.Header().Get("ETag") == "" {
			t.Fatalf("the styles: %d %v", response.Code, response.Header())
		}
		reader, err := gzip.NewReader(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if data, err := io.ReadAll(reader); err != nil || !bytes.Equal(data, css) {
			t.Fatalf("compressed once, not twice: %v", err)
		}
	}
	tag := get("/web.css", true, "").Header().Get("ETag")
	if again := get("/web.css", true, tag); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Fatalf("asked again with its tag: %d", again.Code)
	}
	if plain := get("/web.css", false, ""); plain.Header().Get("Content-Encoding") != "" || !bytes.Equal(plain.Body.Bytes(), css) {
		t.Fatal("a browser without gzip gets the file as it is")
	}
	if image := get("/logo.png", true, ""); image.Header().Get("Content-Encoding") != "" || image.Body.String() != "not text" {
		t.Fatal("an image is sent as it is")
	}
	if missing := get("/missing.css", true, ""); missing.Code != http.StatusNotFound {
		t.Fatalf("a file that is not there: %d", missing.Code)
	}
	if small := get("/tiny.json", true, ""); small.Code != http.StatusOK {
		t.Fatalf("a small file: %d", small.Code)
	}
}
