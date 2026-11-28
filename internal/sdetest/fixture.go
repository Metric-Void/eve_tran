// Package sdetest supplies a minimal, mutable SDE HTTP fixture for integration tests.
package sdetest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"eve-tran/internal/sde"
)

type State struct {
	Release   string
	Build     int64
	ETag      string
	Tables    map[string][]map[string]any
	Versions  map[string]string
	Schemas   map[string]map[string]any
	Failures  map[string]int
	Raw       map[string]string
	Gates     map[string]<-chan struct{}
	Arrivals  map[string]chan<- struct{}
	Redirects map[string]string
}

type Fixture struct {
	Server *httptest.Server
	mu     sync.Mutex
	state  State
	hits   map[string]int
}

func New(tables ...string) *Fixture {
	f := &Fixture{
		hits: map[string]int{},
		state: State{
			Release: "20261127T110709Z", Build: 3754864, ETag: `"fixture-v1"`,
			Tables: map[string][]map[string]any{}, Versions: map[string]string{},
			Schemas: map[string]map[string]any{}, Failures: map[string]int{},
			Raw: map[string]string{}, Gates: map[string]<-chan struct{}{}, Arrivals: map[string]chan<- struct{}{},
			Redirects: map[string]string{},
		},
	}
	for _, table := range tables {
		f.state.Tables[table] = DefaultRecords(table)
		f.state.Versions[table] = "v1"
		f.state.Schemas[table] = Schema(table)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

func (f *Fixture) URL() string { return f.Server.URL + "/tranquility/latest/" }
func (f *Fixture) Close()      { f.Server.Close() }
func (f *Fixture) Change(update func(*State)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	update(&f.state)
}
func (f *Fixture) Hits(suffix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	total := 0
	for path, count := range f.hits {
		if strings.HasSuffix(path, suffix) {
			total += count
		}
	}
	return total
}

func (f *Fixture) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.Path]++
	gate := f.state.Gates[r.URL.Path]
	if arrived := f.state.Arrivals[r.URL.Path]; arrived != nil {
		select {
		case arrived <- struct{}{}:
		default:
		}
	}
	f.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-r.Context().Done():
			return
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if target := f.state.Redirects[r.URL.Path]; target != "" {
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if status := f.state.Failures[r.URL.Path]; status != 0 {
		w.WriteHeader(status)
		return
	}
	if raw, ok := f.state.Raw[r.URL.Path]; ok {
		_, _ = w.Write([]byte(raw))
		return
	}
	if r.URL.Path == "/tranquility/latest/" {
		if r.Header.Get("If-None-Match") == f.state.ETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		manifest := sde.Manifest{Release: f.state.Release, BuildNumber: f.state.Build, Tables: map[string]sde.Table{}}
		for table := range f.state.Tables {
			entry := sde.Table{Version: f.state.Versions[table]}
			entry.JSONL.URL = f.Server.URL + "/tranquility/" + f.state.Release + "/" + table + ".jsonl"
			entry.JSONL.RecordSchemaURL = f.Server.URL + "/tranquility/" + f.state.Release + "/" + table + ".schema.json"
			manifest.Tables[table] = entry
		}
		w.Header().Set("ETag", f.state.ETag)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(manifest)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/tranquility/"), "/")
	if len(parts) != 2 || parts[0] != f.state.Release {
		http.NotFound(w, r)
		return
	}
	filename := parts[1]
	if strings.HasSuffix(filename, ".schema.json") {
		table := strings.TrimSuffix(filename, ".schema.json")
		schema, ok := f.state.Schemas[table]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(schema)
		return
	}
	table := strings.TrimSuffix(filename, ".jsonl")
	rows, ok := f.state.Tables[table]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/jsonl")
	for _, row := range rows {
		_ = json.NewEncoder(w).Encode(row)
	}
}

func Schema(table string) map[string]any {
	spec, _ := sde.Spec(table)
	localized := map[string]any{
		"type": "object", "required": []string{"en"}, "additionalProperties": map[string]any{"type": "string"},
	}
	properties := map[string]any{
		spec.Key:      map[string]any{"type": "integer"},
		"description": map[string]any{"$ref": "#/$defs/Localized"},
		"published":   map[string]any{"type": "boolean"},
		"deleted":     map[string]any{"type": "boolean"},
	}
	if table == "npcCharacters" {
		properties["description"] = map[string]any{"type": "string"}
	}
	required := []string{spec.Key}
	if spec.NameField != "" {
		properties[spec.NameField] = map[string]any{"$ref": "#/$defs/Localized"}
		required = append(required, spec.NameField)
	}
	for _, key := range []string{"groupID", "categoryID", "marketGroupID", "factionID", "solarSystemID", "constellationID", "regionID", "corporationID", "ownerID", "operationID", "typeID", "stationID"} {
		properties[key] = map[string]any{"type": "integer"}
	}
	return map[string]any{
		"$schema":   "https://json-schema.org/draft/2020-12/schema",
		"x-sde-key": spec.Key, "type": "object", "properties": properties,
		"required": required, "additionalProperties": false,
		"$defs": map[string]any{"Localized": localized},
	}
}

func DefaultRecords(table string) []map[string]any {
	switch table {
	case "types":
		return []map[string]any{
			{"typeID": 0, "groupID": 0, "name": map[string]string{"en": "#System"}, "published": false},
			{"typeID": 638, "groupID": 27, "name": map[string]string{"en": "Raven", "zh": "乌鸦级", "fr": "Raven"}, "published": true,
				"description": map[string]string{"en": "<b>Caldari battleship</b> with missile launchers."}},
		}
	case "groups":
		return []map[string]any{{"groupID": 27, "categoryID": 6, "name": map[string]string{"en": "Battleship", "zh": "战列舰"}, "published": true}}
	case "categories":
		return []map[string]any{{"categoryID": 6, "name": map[string]string{"en": "Ship", "zh": "舰船"}, "published": true}}
	case "mapSolarSystems":
		return []map[string]any{{"solarSystemID": 30000142, "regionID": 10000002, "constellationID": 20000020, "name": map[string]string{"en": "Jita", "zh": "吉他"}}}
	case "npcStations":
		return []map[string]any{{"stationID": 60003760, "ownerID": 1000035, "solarSystemID": 30000142, "operationID": 14, "typeID": 52678}}
	case "shipTreeGroups":
		return []map[string]any{{"groupID": 4, "name": map[string]string{"en": "Corvette", "zh": "轻型护卫舰"},
			"description": map[string]string{"en": "Starting ships given free of charge."}}}
	case "accountingEntryTypes":
		return []map[string]any{{"accountingEntryTypeID": 0, "name": map[string]string{"en": "Undefined", "zh": "未定义"}}}
	case "metaGroups":
		return []map[string]any{{"metaGroupID": 1, "name": map[string]string{"en": "Tech I", "zh": "一级科技"}}}
	case "npcCharacters":
		return []map[string]any{{"characterID": 3000001, "corporationID": 1, "name": map[string]string{"en": "Dame Hel", "zh": "达米·希尔"},
			"description": "<b>Chief executive</b> of an NPC corporation."}}
	default:
		spec, _ := sde.Spec(table)
		return []map[string]any{{spec.Key: 1, spec.NameField: map[string]string{"en": "Fixture " + spec.Kind}}}
	}
}
