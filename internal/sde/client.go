package sde

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

var ErrReleaseExpired = errors.New("pinned SDE release is no longer available")

type Options struct {
	ManifestURL    string
	Tables         []string
	RequestTimeout time.Duration
	MaxTableBytes  int64
	MaxRecords     int
}

type Client struct {
	options Options
	base    *url.URL
	http    *http.Client
}

type Manifest struct {
	Release     string           `json:"release"`
	BuildNumber int64            `json:"buildNumber"`
	Tables      map[string]Table `json:"tables"`
}

type Table struct {
	Version string `json:"version"`
	JSONL   struct {
		URL             string `json:"url"`
		RecordSchemaURL string `json:"recordSchemaUrl"`
	} `json:"jsonl"`
}

var releasePattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z$`)
var blobVersionPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func NewClient(options Options) (*Client, error) {
	if err := ValidateTables(options.Tables); err != nil {
		return nil, err
	}
	base, err := url.Parse(options.ManifestURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" || base.RawPath != "" ||
		!strings.HasSuffix(base.Path, "/latest/") {
		return nil, errors.New("SDE manifest URL must be a credential-free HTTP(S) /latest/ URL")
	}
	if options.RequestTimeout <= 0 || options.RequestTimeout > 5*time.Minute ||
		options.MaxTableBytes < 1 || options.MaxTableBytes > 1<<30 ||
		options.MaxRecords < 1 || options.MaxRecords > 2000000 {
		return nil, errors.New("invalid SDE download budgets")
	}
	tables := append([]string{}, options.Tables...)
	sort.Strings(tables)
	options.Tables = tables
	client := &Client{options: options, base: base}
	client.http = &http.Client{
		Timeout: options.RequestTimeout,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) > 3 || request.URL.Scheme != base.Scheme || request.URL.Host != base.Host ||
				request.URL.User != nil || request.URL.RawQuery != "" || request.URL.Fragment != "" {
				return errors.New("SDE redirects must remain on the configured origin")
			}
			return nil
		},
	}
	return client, nil
}

// SourceID separates deployments/table selections and normalization revisions.
func (c *Client) SourceID() string {
	data := c.base.String() + "\n" + strings.Join(c.options.Tables, "\n") + "\n" + NormalizerVersion
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

func (c *Client) Tables() []string { return TableOrder(c.options.Tables) }

func (c *Client) FetchManifest(ctx context.Context, etag string) (Manifest, string, bool, error) {
	response, err := c.get(ctx, c.base.String(), etag, "")
	if err != nil {
		return Manifest{}, "", false, err
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotModified {
		if etag == "" {
			return Manifest{}, "", false, errors.New("SDE returned 304 without a cached generation")
		}
		return Manifest{}, etag, false, nil
	}
	if response.StatusCode != http.StatusOK {
		return Manifest{}, "", false, errors.New("SDE manifest request failed")
	}
	data, err := boundedRead(response.Body, 4<<20)
	if err != nil {
		return Manifest{}, "", false, err
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil || !releasePattern.MatchString(manifest.Release) ||
		manifest.BuildNumber < 1 || len(manifest.Tables) == 0 {
		return Manifest{}, "", false, errors.New("invalid SDE release manifest")
	}
	for _, table := range c.options.Tables {
		entry, ok := manifest.Tables[table]
		if !ok || strings.TrimSpace(entry.Version) == "" || len(entry.Version) > 256 {
			return Manifest{}, "", false, errors.New("SDE manifest is missing selected table versions")
		}
		for suffix, location := range map[string]string{
			".jsonl": entry.JSONL.URL, ".schema.json": entry.JSONL.RecordSchemaURL,
		} {
			if !c.pinnedURL(location, manifest.Release, table+suffix) {
				return Manifest{}, "", false, errors.New("SDE table links must be release-pinned on the configured origin")
			}
		}
	}
	rootPath := strings.TrimSuffix(c.base.Path, "latest/")
	if path := response.Request.URL.Path; path != c.base.Path && path != rootPath+manifest.Release+"/" {
		return Manifest{}, "", false, errors.New("SDE manifest redirect does not match its release")
	}
	return manifest, response.Header.Get("ETag"), true, nil
}

func (c *Client) pinnedURL(location, release, filename string) bool {
	u, err := url.Parse(location)
	if err != nil || u.Scheme != c.base.Scheme || u.Host != c.base.Host ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return false
	}
	root := strings.TrimSuffix(c.base.Path, "latest/")
	return u.Path == root+release+"/"+filename
}

func blobPath(version, suffix string) string {
	if !blobVersionPattern.MatchString(version) {
		return ""
	}
	return "/blobs/" + version + suffix
}

func (c *Client) get(ctx context.Context, location, etag, blob string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, errors.New("could not construct SDE request")
	}
	request.Header.Set("User-Agent", "eve-tran/0.1 (EVE localization synchronizer)")
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	httpClient := *c.http
	if location != c.base.String() {
		httpClient.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if err := c.http.CheckRedirect(next, via); err != nil {
				return err
			}
			if len(via) != 1 || blob == "" || next.URL.Path != blob ||
				next.URL.RawPath != "" || next.URL.Fragment != "" {
				return errors.New("pinned SDE redirects must match the manifest's content-addressed blob")
			}
			return nil
		}
	}
	response, err := httpClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("SDE HTTP request failed or timed out")
	}
	if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusGone {
		response.Body.Close()
		return nil, ErrReleaseExpired
	}
	if location != c.base.String() && response.Request.URL.String() != request.URL.String() &&
		(blob == "" || response.Request.URL.Path != blob) {
		response.Body.Close()
		return nil, errors.New("pinned SDE resources must not redirect to another URL")
	}
	return response, nil
}

// StreamTable validates the pinned official schema and each JSONL record before
// handing normalized records to a transactional writer. It never buffers a table.
func (c *Client) StreamTable(ctx context.Context, manifest Manifest, table string, write func(Record) error) (int, string, error) {
	spec, ok := Spec(table)
	entry, listed := manifest.Tables[table]
	if !ok || !listed || !c.pinnedURL(entry.JSONL.URL, manifest.Release, table+".jsonl") ||
		!c.pinnedURL(entry.JSONL.RecordSchemaURL, manifest.Release, table+".schema.json") {
		return 0, "", errors.New("invalid pinned SDE table")
	}
	response, err := c.get(ctx, entry.JSONL.RecordSchemaURL, "", blobPath(entry.Version, ".schema.json"))
	if err != nil {
		return 0, "", err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return 0, "", errors.New("SDE schema request failed")
	}
	schemaBytes, err := boundedRead(response.Body, 4<<20)
	response.Body.Close()
	if err != nil {
		return 0, "", err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaBytes))
	if err != nil {
		return 0, "", errors.New("SDE schema is not valid JSON")
	}
	root, ok := doc.(map[string]any)
	if !ok || root["x-sde-key"] != spec.Key ||
		root["$schema"] != "https://json-schema.org/draft/2020-12/schema" || !localRefs(doc) {
		return 0, "", errors.New("unsupported SDE schema key or external reference")
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource(entry.JSONL.RecordSchemaURL, doc); err != nil {
		return 0, "", errors.New("unsupported SDE schema")
	}
	compiled, err := compiler.Compile(entry.JSONL.RecordSchemaURL)
	if err != nil {
		return 0, "", errors.New("could not compile SDE schema")
	}
	response, err = c.get(ctx, entry.JSONL.URL, "", blobPath(entry.Version, ".jsonl"))
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, "", errors.New("SDE table request failed")
	}
	limited := &io.LimitedReader{R: response.Body, N: c.options.MaxTableBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64<<10), 2<<20)
	count := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return 0, "", err
		}
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 || !utf8.Valid(line) {
			return 0, "", errors.New("SDE JSONL contains an empty record")
		}
		count++
		if count > c.options.MaxRecords {
			return 0, "", errors.New("SDE table exceeds record budget")
		}
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
		if err != nil || compiled.Validate(value) != nil {
			return 0, "", fmt.Errorf("SDE table %s record %d violates its schema", table, count)
		}
		entity, err := Normalize(table, line)
		if err != nil {
			return 0, "", fmt.Errorf("SDE table %s record %d could not be normalized", table, count)
		}
		if err := write(entity); err != nil {
			return 0, "", err
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, "", errors.New("SDE JSONL stream was truncated, invalid, or exceeded the line budget")
	}
	if limited.N <= 0 || count == 0 {
		return 0, "", errors.New("SDE table is empty or exceeds byte budget")
	}
	digest := sha256.Sum256(schemaBytes)
	return count, hex.EncodeToString(digest[:]), nil
}

func boundedRead(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("SDE response could not be read within its byte budget")
	}
	return data, nil
}

// Disallow schema-controlled filesystem/network fetches. CCP's definitions are
// self-contained; local references are sufficient for the supported API.
func localRefs(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if key == "$schema" && child != "https://json-schema.org/draft/2020-12/schema" {
				return false
			}
			if key == "$ref" || key == "$dynamicRef" {
				ref, ok := child.(string)
				if !ok || !strings.HasPrefix(ref, "#") {
					return false
				}
			}
			if key == "$id" {
				return false
			}
			if !localRefs(child) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !localRefs(child) {
				return false
			}
		}
	}
	return true
}
