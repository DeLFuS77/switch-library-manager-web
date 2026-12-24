package db

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/dtrunk90/switch-library-manager-web/settings"
	"github.com/klauspost/compress/zstd"
	"go.uber.org/zap"
)

const (
	// the titles database is more than 100 MB; nothing it downloads is larger than this
	maxDownloadSize = 1 << 30
	// a cover or screenshot
	maxImageSize = 20 << 20
	// the memory a compressed download may need: the files are compressed with zstd -19, which
	// needs 8 MB, and --long would need up to 128 MB
	maxCompressionWindow = 1 << 27
)

// maxDecompressedSize is the largest a compressed download may grow to; the tests set a small one.
var maxDecompressedSize int64 = maxDownloadSize

// publicClient downloads the covers named by the titles database: only from addresses on
// the internet, so a changed database cannot make the app call services of the local network.
var publicClient = &http.Client{
	Timeout: 2 * time.Minute,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
			Control: publicAddressOnly,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("too many redirects")
		}
		return nil
	},
}

// downloadURLRegex is the form of every address the app downloads from: http or https and a
// host. The addresses of one's own in the settings have it too; anything else is refused before
// a request is made.
var downloadURLRegex = regexp.MustCompile(`^https?://[^/?#\s]+([/?#]\S*)?$`)

// errNotHttpUrl is the failure of an address that is not an http or https one.
var errNotHttpUrl = errors.New("not an http or https address")

// AllowLocalDownloads lets the tests download covers from servers on this computer.
var AllowLocalDownloads = false

// publicAddressOnly refuses connections to this computer and to private networks, unless
// the downloads go through a proxy (which is then on the local network).
func publicAddressOnly(network string, address string, _ syscall.RawConn) error {
	if AllowLocalDownloads {
		return nil
	}
	if os.Getenv("HTTPS_PROXY") != "" || os.Getenv("https_proxy") != "" || os.Getenv("HTTP_PROXY") != "" || os.Getenv("http_proxy") != "" {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return fmt.Errorf("address %s is not on the internet", host)
	}
	return nil
}

// httpClient downloads the titles database: from the internet only too, so an address set in
// settings.json cannot make the app call services of the local network.
var httpClient = &http.Client{
	// titles.json is >100MB, so allow slow connections to finish the download
	Timeout: 10 * time.Minute,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout: 5 * time.Second,
			Control: publicAddressOnly,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	},
}

type ProgressUpdater interface {
	UpdateProgress(curr int, total int, message string)
}

// LoadAndUpdateFile downloads a JSON file from the first URL that answers with a valid
// document and stores it at filePath. If no URL provides a newer version, the local copy
// is used. The returned file must be closed by the caller.
func LoadAndUpdateFile(urls []string, filePath string, etag string) (*os.File, string, error) {
	result, err := LoadAndUpdate(urls, filePath, etag)
	return result.File, result.Etag, err
}

// UpdateResult is the outcome of LoadAndUpdate.
type UpdateResult struct {
	// the up to date file, to be closed by the caller
	File *os.File
	Etag string
	// a new version was downloaded; false when the local copy is used
	Updated bool
	// why no URL gave the file, when the local copy is used because of a failure (nil when the
	// local copy is up to date); it wraps ErrNoConnection when no server answered at all
	Failure error
}

// ErrNoConnection is the failure of a download that got no answer at all from any of its
// servers, as when the computer has no connection to the internet.
var ErrNoConnection = errors.New("no connection to the servers")

// unanswered is the failure of a request that got no answer from its server.
type unanswered struct{ error }

func (e unanswered) Unwrap() error { return e.error }

// notFoundAnswer is the failure of a request whose server answered that there is no such file.
type notFoundAnswer struct{ error }

func (e notFoundAnswer) Unwrap() error { return e.error }

// IsNotFoundAnswer tells whether a download failed because its server answered that the file
// is not there (404 or 410), and not because it could not be asked or failed itself.
func IsNotFoundAnswer(err error) bool {
	var notFound notFoundAnswer
	return errors.As(err, &notFound)
}

// LoadAndUpdate is LoadAndUpdateFile, also telling whether a new version was downloaded.
// Downloads are streamed to a temporary file, checked for truncation and for a valid JSON
// document, and only then replace the local copy, so an interrupted download never
// damages it. A URL that ends with settings.COMPRESSED_SUFFIX is decompressed as it is
// downloaded. Temporary failures are retried before the next URL is tried; when the first
// URL got no answer at all, the next ones are tried once, as retrying them too would only make
// a computer with no connection wait longer.
func LoadAndUpdate(urls []string, filePath string, etag string) (UpdateResult, error) {
	return loadAndUpdate(urls, filePath, etag, false)
}

// LoadAndUpdateAllowingEmpty is LoadAndUpdate for files that may be an empty object.
func LoadAndUpdateAllowingEmpty(urls []string, filePath string, etag string) (UpdateResult, error) {
	return loadAndUpdate(urls, filePath, etag, true)
}

// LoadAndUpdateChecked is LoadAndUpdate for files that are not JSON: check tells whether a
// download is good before it replaces the local copy.
func LoadAndUpdateChecked(urls []string, filePath string, etag string, check func(path string) error) (UpdateResult, error) {
	return loadAndUpdateWith(urls, filePath, etag, check)
}

// FetchSmall downloads a small text file, at most limit bytes.
func FetchSmall(url string, limit int64) (string, error) {
	if !downloadURLRegex.MatchString(url) {
		return "", errNotHttpUrl
	}
	resp, err := httpClient.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("got a non 200 response - " + resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	return string(data), err
}

func loadAndUpdate(urls []string, filePath string, etag string, allowEmpty bool) (UpdateResult, error) {
	return loadAndUpdateWith(urls, filePath, etag, func(path string) error {
		if err := validateJsonObjectFile(path); err != nil && !(allowEmpty && errors.Is(err, errEmptyJsonObject)) {
			return fmt.Errorf("malformed json file: %w", err)
		}
		return nil
	})
}

func loadAndUpdateWith(urls []string, filePath string, etag string, check func(path string) error) (UpdateResult, error) {
	tmpName := filePath + ".tmp"
	defer os.Remove(tmpName)

	attempts := downloadAttempts
	var failure error
	tried, unansweredUrls := 0, 0
	for i, url := range urls {
		if url == "" {
			continue
		}
		// an etag is only meaningful for the URL it came from: the first one, or the second when
		// the first is the same file compressed, as either may have given it
		requestEtag := etag
		if i > 0 && !(i == 1 && urls[0] == url+settings.COMPRESSED_SUFFIX) {
			requestEtag = ""
		}

		newEtag, err := downloadWithRetries(url, requestEtag, tmpName, attempts)
		if err != nil {
			zap.S().Infof("file [%v] was not downloaded, reason - [%v]", url, err)
			if errors.Is(err, errNotModified) {
				failure = nil
				break
			}
			tried++
			failure = err
			var noAnswer unanswered
			if errors.As(err, &noAnswer) {
				unansweredUrls++
				attempts = 1
			}
			continue
		}

		if err := check(tmpName); err != nil {
			zap.S().Infof("ignoring new update [%v], reason - [%v]", url, err)
			tried++
			failure = err
			continue
		}

		if err := os.Rename(tmpName, filePath); err != nil {
			return UpdateResult{}, err
		}
		file, err := os.Open(filePath)
		if err != nil {
			return UpdateResult{}, err
		}
		return UpdateResult{File: file, Etag: newEtag, Updated: true}, nil
	}

	if tried > 0 && unansweredUrls == tried {
		failure = fmt.Errorf("%w: %v", ErrNoConnection, failure)
	}
	return localCopy(filePath, etag, failure)
}

// LoadLocal is LoadAndUpdate with no download: the local copy, as when there is no connection.
func LoadLocal(filePath string, etag string) (UpdateResult, error) {
	return localCopy(filePath, etag, nil)
}

// localCopy opens the local copy of a file that was not downloaded, because of failure if any.
func localCopy(filePath string, etag string, failure error) (UpdateResult, error) {
	fileInfo, err := os.Stat(filePath)
	if err != nil || fileInfo.Size() == 0 {
		zap.S().Infof("Local file [%v] is missing, empty or corrupted", filePath)
		if failure != nil {
			return UpdateResult{}, fmt.Errorf("unable to download %v: %w", filepath.Base(filePath), failure)
		}
		return UpdateResult{}, errors.New("unable to download " + filepath.Base(filePath))
	}

	file, err := os.Open(filePath)
	if err != nil {
		return UpdateResult{}, err
	}
	return UpdateResult{File: file, Etag: etag, Failure: failure}, nil
}

// downloadAttempts and RetryDelay control how often a temporary failure is retried; the
// delay doubles after every attempt. The tests set a short delay.
var (
	downloadAttempts = 3
	RetryDelay       = 2 * time.Second
)

// errPermanent marks failures that a retry cannot fix, such as a 404.
type errPermanent struct{ error }

func downloadWithRetries(url string, etag string, target string, attempts int) (string, error) {
	delay := RetryDelay
	var err error
	for attempt := 1; attempt <= attempts; attempt++ {
		var newEtag string
		newEtag, err = downloadToFile(url, etag, target)
		var permanent errPermanent
		if err == nil || errors.Is(err, errNotModified) || errors.As(err, &permanent) {
			return newEtag, err
		}
		if attempt < attempts {
			zap.S().Infof("downloading [%v] failed (attempt %v of %v), retrying in %v - %v", url, attempt, attempts, delay, err)
			time.Sleep(delay)
			delay *= 2
		}
	}
	return "", err
}

// downloadToFile streams url into target, decompressed if it is a compressed file, and returns
// the etag of the response.
func downloadToFile(url string, etag string, target string) (string, error) {
	if !downloadURLRegex.MatchString(url) {
		return "", errPermanent{errNotHttpUrl}
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return "", errPermanent{err}
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return "", unanswered{err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return "", errNotModified
	}
	if resp.StatusCode != http.StatusOK {
		err := errors.New("got a non 200 response - " + resp.Status)
		// server errors and rate limits are usually temporary
		if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
			return "", err
		}
		return "", errPermanent{err}
	}

	file, err := os.Create(target)
	if err != nil {
		return "", errPermanent{err}
	}
	output := &recordingWriter{writer: file}
	body := &countingReader{reader: resp.Body}
	var copyErr error
	if strings.HasSuffix(url, settings.COMPRESSED_SUFFIX) {
		copyErr = decompressDownload(output, body)
	} else {
		_, copyErr = io.Copy(output, body)
	}
	closeErr := file.Close()
	if copyErr != nil {
		// a disk that is full or cannot be written is not mended by downloading again
		if output.err != nil {
			return "", errPermanent{output.err}
		}
		return "", copyErr
	}
	if closeErr != nil {
		return "", errPermanent{closeErr}
	}
	if resp.ContentLength >= 0 && body.read != resp.ContentLength {
		return "", fmt.Errorf("download incomplete, got %v of %v bytes", body.read, resp.ContentLength)
	}

	return resp.Header.Get("Etag"), nil
}

// decompressDownload writes the file compressed with zstd that source holds, refusing one larger
// than maxDecompressedSize: a small file that grows without end must not fill the disk.
func decompressDownload(output io.Writer, source io.Reader) error {
	decoder, err := zstd.NewReader(source, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxCompressionWindow))
	if err != nil {
		return errPermanent{err}
	}
	defer decoder.Close()
	written, err := io.Copy(output, io.LimitReader(decoder, maxDecompressedSize+1))
	if errors.Is(err, zstd.ErrMagicMismatch) {
		// not a compressed file at all, as a page the server gives for any address
		return errPermanent{err}
	}
	if err != nil {
		return err
	}
	if written > maxDecompressedSize {
		return errPermanent{errors.New("the file is too large")}
	}
	return nil
}

// countingReader counts the bytes read, to tell a download cut short.
type countingReader struct {
	reader io.Reader
	read   int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.read += int64(n)
	return n, err
}

// recordingWriter keeps the error of a write, to tell it from an error of the download.
type recordingWriter struct {
	writer io.Writer
	err    error
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	if err != nil {
		w.err = err
	}
	return n, err
}

// validateJsonObjectFile checks that the file holds one non-empty JSON object. The
// document is read token by token, so a file of hundreds of megabytes is not loaded.
var errEmptyJsonObject = errors.New("empty JSON object")

func validateJsonObjectFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	decoder := json.NewDecoder(bufio.NewReader(file))
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if delim, ok := token.(json.Delim); !ok || delim != '{' {
		return errors.New("not a JSON object")
	}
	if !decoder.More() {
		return errEmptyJsonObject
	}
	depth := 1
	for depth > 0 {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		if delim, ok := token.(json.Delim); ok {
			switch delim {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected data after the JSON object")
	}
	return nil
}

func decodeToJsonObject(reader io.Reader, target interface{}) error {
	err := json.NewDecoder(reader).Decode(target)
	return err
}

var errNotModified = errors.New("no new updates")

// download gets a URL, refusing answers larger than limit.
func download(client *http.Client, url string, etag string, limit int64) ([]byte, string, error) {
	if !downloadURLRegex.MatchString(url) {
		return nil, "", errNotHttpUrl
	}
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, "", err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", unanswered{err}
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		return nil, "", errNotModified
	}

	if resp.StatusCode != http.StatusOK {
		err := errors.New("got a non 200 response - " + resp.Status)
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
			return nil, "", notFoundAnswer{err}
		}
		return nil, "", err
	}

	if resp.ContentLength > limit {
		return nil, "", errors.New("the file is too large")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", err
	}
	if int64(len(body)) > limit {
		return nil, "", errors.New("the file is too large")
	}
	//getting the new etag
	return body, resp.Header.Get("Etag"), nil
}

// saveFile writes the content to a temporary file first, so an interrupted write never
// replaces a valid file with a truncated one.
func saveFile(bytes []byte, fileName string) (*os.File, error) {
	tmpName := fileName + ".tmp"
	if err := os.WriteFile(tmpName, bytes, 0644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpName, fileName); err != nil {
		os.Remove(tmpName)
		return nil, err
	}

	return os.Open(fileName)
}

// DownloadFile downloads url to filePath unless a non-empty copy already exists.
func DownloadFile(url string, filePath string) error {
	if fileInfo, err := os.Stat(filePath); err == nil && fileInfo.Size() > 0 {
		return nil
	}

	if !strings.HasPrefix(url, "https://") && !AllowLocalDownloads {
		return errors.New("only https downloads are allowed")
	}
	bytes, _, err := download(publicClient, url, "", maxImageSize)
	if err != nil {
		zap.S().Infof("file [%v] was not downloaded, reason - [%v]", url, err)
		return err
	}

	// the covers and the screenshots, which come much larger than they need to be
	file, err := saveFile(SmallerPicture(bytes), filePath)
	if err != nil {
		return err
	}
	return file.Close()
}
