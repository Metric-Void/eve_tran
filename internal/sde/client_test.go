package sde_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"eve-tran/internal/sde"
	"eve-tran/internal/sdetest"
)

func options(url string, tables ...string) sde.Options {
	return sde.Options{ManifestURL: url, Tables: tables, RequestTimeout: time.Second, MaxTableBytes: 1 << 20, MaxRecords: 100}
}

func TestAdditionalLocalizedTables(t *testing.T) {
	tables := []string{"shipTreeGroups", "accountingEntryTypes", "metaGroups", "npcCharacters", "npcCorporations"}
	fixture := sdetest.New(tables...)
	defer fixture.Close()
	client, err := sde.NewClient(options(fixture.URL(), tables...))
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, _, err := client.FetchManifest(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	dictionary := sde.Dictionary{}
	for _, table := range client.Tables() {
		count, _, err := client.StreamTable(context.Background(), manifest, table, func(record sde.Record) error {
			dictionary.Remember(table, record)
			doc := sde.Flatten(table, record, dictionary)
			if !record.Searchable || doc.Names["en"] == "" || !strings.HasPrefix(doc.Context, "EVE ") {
				t.Fatalf("missing localized translation document for %s", table)
			}
			if table == "npcCharacters" && (!strings.Contains(doc.Context, "Chief executive") ||
				!strings.Contains(doc.Context, "NPC corporation: Fixture NPC corporation.") ||
				strings.Contains(doc.Context, "<b>")) {
				t.Fatalf("NPC character description/context malformed: %s", doc.Context)
			}
			raw, _ := json.Marshal(doc)
			if strings.Contains(string(raw), "characterID") || strings.Contains(string(raw), "corporationID") {
				t.Fatal("flat translation document retained game relationships")
			}
			return nil
		})
		if err != nil || count != 1 {
			t.Fatalf("%s streaming: count=%d err=%v", table, count, err)
		}
	}
	for _, table := range tables[:4] {
		found := false
		for _, name := range sde.DefaultTables() {
			found = found || name == table
		}
		if !found {
			t.Fatalf("%s not included by default", table)
		}
	}
}

func TestManifestETagAndStreaming(t *testing.T) {
	fixture := sdetest.New("types")
	defer fixture.Close()
	client, err := sde.NewClient(options(fixture.URL(), "types"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, etag, changed, err := client.FetchManifest(context.Background(), "")
	if err != nil || !changed || manifest.Release != "20261127T110709Z" || etag == "" {
		t.Fatalf("manifest: %#v %v", manifest, err)
	}
	var records []sde.Record
	count, schemaHash, err := client.StreamTable(context.Background(), manifest, "types", func(entity sde.Record) error {
		records = append(records, entity)
		return nil
	})
	if err != nil || count != 2 || schemaHash == "" || records[0].ID != 0 || records[0].Searchable ||
		records[1].Names["zh"] != "乌鸦级" || records[1].Links["groupID"] != "groups:27" {
		t.Fatalf("normalized records: %#v %v", records, err)
	}
	if strings.Contains(records[1].Description, "<b>") {
		t.Fatal("description markup was not stripped")
	}
	_, _, changed, err = client.FetchManifest(context.Background(), etag)
	if err != nil || changed {
		t.Fatal("conditional manifest request did not return unchanged")
	}
}

func TestMalformedAndBoundedTables(t *testing.T) {
	for _, test := range []struct {
		name, raw  string
		maxBytes   int64
		maxRecords int
	}{
		{"malformed", "{", 1 << 20, 100},
		{"schema violation", `{"typeID":638,"name":{"en":42}}`, 1 << 20, 100},
		{"empty", "", 1 << 20, 100},
		{"blank line", "\n", 1 << 20, 100},
		{"byte limit", `{"typeID":638,"name":{"en":"Raven"}}`, 10, 100},
		{"record limit", "", 1 << 20, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := sdetest.New("types")
			defer fixture.Close()
			if test.name != "record limit" {
				fixture.Change(func(state *sdetest.State) { state.Raw["/tranquility/"+state.Release+"/types.jsonl"] = test.raw })
			}
			opts := options(fixture.URL(), "types")
			opts.MaxTableBytes, opts.MaxRecords = test.maxBytes, test.maxRecords
			client, err := sde.NewClient(opts)
			if err != nil {
				t.Fatal(err)
			}
			manifest, _, _, err := client.FetchManifest(context.Background(), "")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := client.StreamTable(context.Background(), manifest, "types", func(sde.Record) error { return nil }); err == nil {
				t.Fatal("invalid stream was accepted")
			}
		})
	}
}

func TestRejectUnpinnedManifestAndExternalSchema(t *testing.T) {
	for _, external := range []bool{false, true} {
		fixture := sdetest.New("types")
		fixture.Change(func(state *sdetest.State) {
			if external {
				state.Schemas["types"]["$ref"] = "file:///etc/passwd"
			} else {
				state.Raw["/tranquility/latest/"] = `{"release":"20261127T110709Z","buildNumber":1,"tables":{"types":{"version":"v1","jsonl":{"url":"https://elsewhere.example/types.jsonl","recordSchemaUrl":"https://elsewhere.example/types.schema.json"}}}}`
			}
		})
		client, err := sde.NewClient(options(fixture.URL(), "types"))
		if err != nil {
			t.Fatal(err)
		}
		manifest, _, _, err := client.FetchManifest(context.Background(), "")
		if external && err == nil {
			_, _, err = client.StreamTable(context.Background(), manifest, "types", func(sde.Record) error { return nil })
		}
		fixture.Close()
		if err == nil {
			t.Fatal("unsafe manifest/schema accepted")
		}
	}
}

func TestPinnedResourceRedirectCannotMixReleases(t *testing.T) {
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tranquility/latest/":
			json.NewEncoder(w).Encode(map[string]any{
				"release": "20261127T110709Z", "buildNumber": 1,
				"tables": map[string]any{"types": map[string]any{"version": "v1", "jsonl": map[string]string{
					"url":             server.URL + "/tranquility/20261127T110709Z/types.jsonl",
					"recordSchemaUrl": server.URL + "/tranquility/20261127T110709Z/types.schema.json",
				}}},
			})
		default:
			http.Redirect(w, r, "/another-release.schema.json", http.StatusFound)
		}
	}))
	defer server.Close()
	client, err := sde.NewClient(options(server.URL+"/tranquility/latest/", "types"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, _, _, err := client.FetchManifest(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := client.StreamTable(context.Background(), manifest, "types", func(sde.Record) error { return nil }); err == nil {
		t.Fatal("pinned-resource redirect was accepted")
	}
}

func TestContentAddressedRedirectsMatchManifestVersion(t *testing.T) {
	for _, valid := range []bool{true, false} {
		fixture := sdetest.New("types")
		version := strings.Repeat("a", 64)
		targetVersion := version
		if !valid {
			targetVersion = strings.Repeat("b", 64)
		}
		fixture.Change(func(state *sdetest.State) {
			state.Versions["types"] = version
			schema, _ := json.Marshal(state.Schemas["types"])
			state.Redirects["/tranquility/"+state.Release+"/types.schema.json"] = "/blobs/" + targetVersion + ".schema.json"
			state.Redirects["/tranquility/"+state.Release+"/types.jsonl"] = "/blobs/" + targetVersion + ".jsonl"
			state.Raw["/blobs/"+targetVersion+".schema.json"] = string(schema)
			state.Raw["/blobs/"+targetVersion+".jsonl"] = `{"typeID":638,"name":{"en":"Raven"}}` + "\n"
		})
		client, err := sde.NewClient(options(fixture.URL(), "types"))
		if err != nil {
			t.Fatal(err)
		}
		manifest, _, _, err := client.FetchManifest(context.Background(), "")
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = client.StreamTable(context.Background(), manifest, "types", func(sde.Record) error { return nil })
		if valid && err != nil {
			t.Fatal("matching content-addressed redirect rejected:", err)
		}
		if !valid && (err == nil || fixture.Hits(targetVersion+".schema.json") != 0) {
			t.Fatal("mismatched content-addressed blob was requested")
		}
		fixture.Close()
	}
}

func TestStationMetadataIsNotIngestedAsTranslation(t *testing.T) {
	if err := sde.ValidateTables([]string{"npcStations"}); err == nil {
		t.Fatal("station metadata without localized names is not a translation table")
	}
}

func TestFlattenRetainsTranslationNotIDsOrRelations(t *testing.T) {
	dictionary := sde.Dictionary{}
	for _, table := range []string{"categories", "groups"} {
		raw, _ := json.Marshal(sdetest.DefaultRecords(table)[0])
		record, err := sde.Normalize(table, raw)
		if err != nil {
			t.Fatal(err)
		}
		dictionary.Remember(table, record)
	}
	raw, _ := json.Marshal(sdetest.DefaultRecords("types")[1])
	record, err := sde.Normalize("types", raw)
	if err != nil {
		t.Fatal(err)
	}
	doc := sde.Flatten("types", record, dictionary)
	data, _ := json.Marshal(doc)
	if doc.Names["zh"] != "乌鸦级" || !strings.Contains(doc.Context, "Battleship") || !strings.Contains(doc.Context, "Ship") {
		t.Fatalf("human-readable joined context missing: %#v", doc)
	}
	for _, unwanted := range []string{`"id"`, `"links"`, `"groupID"`, "638", ":27"} {
		if strings.Contains(string(data), unwanted) {
			t.Fatalf("source identity/relations leaked into translation record: %s", unwanted)
		}
	}
}
