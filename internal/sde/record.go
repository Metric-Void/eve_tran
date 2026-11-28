// Package sde reshapes CCP static data into translation-only documents.
package sde

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"eve-tran/internal/glossary"
)

const NormalizerVersion = "2-flat"

type TableSpec struct {
	Kind      string
	Key       string
	NameField string
}

var tableSpecs = map[string]TableSpec{
	"types":                {"type", "typeID", "name"},
	"groups":               {"item group", "groupID", "name"},
	"categories":           {"item category", "categoryID", "name"},
	"marketGroups":         {"market group", "marketGroupID", "name"},
	"mapSolarSystems":      {"solar system", "solarSystemID", "name"},
	"mapConstellations":    {"constellation", "constellationID", "name"},
	"mapRegions":           {"region", "regionID", "name"},
	"factions":             {"faction", "factionID", "name"},
	"npcCorporations":      {"NPC corporation", "corporationID", "name"},
	"stationOperations":    {"station operation", "operationID", "operationName"},
	"shipTreeGroups":       {"ship tree group", "groupID", "name"},
	"accountingEntryTypes": {"accounting entry type", "accountingEntryTypeID", "name"},
	"metaGroups":           {"meta group", "metaGroupID", "name"},
	"npcCharacters":        {"NPC character", "characterID", "name"},
}

var dependencies = map[string][]string{
	"groups":            {"categories"},
	"types":             {"groups", "categories", "marketGroups", "factions"},
	"mapRegions":        {"factions"},
	"mapConstellations": {"mapRegions", "factions"},
	"mapSolarSystems":   {"mapConstellations", "mapRegions", "factions"},
	"npcCorporations":   {"factions", "mapSolarSystems"},
	"npcCharacters":     {"npcCorporations"},
}

func Spec(table string) (TableSpec, bool) {
	spec, ok := tableSpecs[table]
	return spec, ok
}

func DefaultTables() []string {
	return []string{
		"types", "groups", "categories", "marketGroups", "mapSolarSystems",
		"mapConstellations", "mapRegions", "factions", "npcCorporations",
		"shipTreeGroups", "accountingEntryTypes", "metaGroups", "npcCharacters",
	}
}

func ValidateTables(tables []string) error {
	if len(tables) == 0 || len(tables) > len(tableSpecs) {
		return errors.New("SDE requires a nonempty supported translation-table selection")
	}
	seen := map[string]bool{}
	for _, table := range tables {
		if _, ok := tableSpecs[table]; !ok || seen[table] {
			return errors.New("SDE translation tables must provide localized names and be unique")
		}
		seen[table] = true
	}
	return nil
}

// Dependencies returns selected upstream tables needed to construct readable
// context. IDs and edges exist only in this transient ingestion dictionary.
func Dependencies(table string, selected []string) []string {
	available := map[string]bool{}
	for _, name := range selected {
		available[name] = true
	}
	seen := map[string]bool{}
	var walk func(string)
	walk = func(name string) {
		for _, parent := range dependencies[name] {
			if available[parent] && !seen[parent] {
				seen[parent] = true
				walk(parent)
			}
		}
	}
	walk(table)
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func TableOrder(selected []string) []string {
	remaining := append([]string{}, selected...)
	sort.Strings(remaining)
	out, done := []string{}, map[string]bool{}
	for len(out) < len(remaining) {
		for _, name := range remaining {
			if done[name] {
				continue
			}
			ready := true
			for _, dep := range Dependencies(name, selected) {
				if !done[dep] {
					ready = false
				}
			}
			if ready {
				out, done[name] = append(out, name), true
			}
		}
	}
	return out
}

// Record is deliberately transient. Only Document is serialized into PostgreSQL.
type Record struct {
	ID          int64
	Names       map[string]string
	Links       map[string]string
	Description string
	Searchable  bool
}

type Summary struct {
	Names map[string]string
	Links map[string]string
}

type Dictionary map[string]map[int64]Summary

func (d Dictionary) Remember(table string, record Record) {
	if d[table] == nil {
		d[table] = map[int64]Summary{}
	}
	d[table][record.ID] = Summary{Names: record.Names, Links: record.Links}
}

// Document contains no game IDs, graph edges, coordinates, or gameplay attributes.
type Document struct {
	Names   map[string]string `json:"names"`
	Context string            `json:"context"`
}

func (d Document) Key() string {
	data, _ := json.Marshal(d)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (d Document) Candidate() glossary.Term {
	return glossary.Term{
		ID: "sde:" + d.Key(), Names: d.Names, Policy: "prefer", Context: d.Context, Source: "sde",
	}
}

var tags = regexp.MustCompile(`<[^>]*>`)

func PlainText(value string, maxRunes int) string {
	value = strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(value, " "))), " ")
	runes := []rune(value)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return value
}

func Normalize(table string, raw []byte) (Record, error) {
	spec, ok := Spec(table)
	if !ok {
		return Record{}, errors.New("unsupported SDE translation table")
	}
	var input map[string]json.RawMessage
	if err := json.Unmarshal(raw, &input); err != nil {
		return Record{}, errors.New("invalid SDE record")
	}
	var record Record
	if err := json.Unmarshal(input[spec.Key], &record.ID); err != nil || record.ID < 0 {
		return Record{}, errors.New("SDE record requires a nonnegative source key")
	}
	if err := json.Unmarshal(input[spec.NameField], &record.Names); err != nil {
		return Record{}, errors.New("SDE name must be a localization map")
	}
	for lang, name := range record.Names {
		if !utf8.ValidString(name) || len(name) > 16384 || strings.ContainsRune(name, 0) {
			return Record{}, errors.New("invalid localized SDE name")
		}
		if strings.TrimSpace(name) == "" {
			delete(record.Names, lang)
		}
	}
	if description, ok := input["description"]; ok {
		if table == "npcCharacters" {
			var text string
			if err := json.Unmarshal(description, &text); err != nil {
				return Record{}, errors.New("NPC character description must be plain text")
			}
			record.Description = PlainText(text, 1000)
		} else {
			var localized map[string]string
			if err := json.Unmarshal(description, &localized); err != nil {
				return Record{}, errors.New("SDE description must be a localization map")
			}
			record.Description = PlainText(localized["en"], 1000)
		}
	}
	record.Links = map[string]string{}
	for field, parentTable := range map[string]string{
		"groupID": "groups", "categoryID": "categories", "marketGroupID": "marketGroups",
		"factionID": "factions", "solarSystemID": "mapSolarSystems",
		"constellationID": "mapConstellations", "regionID": "mapRegions",
		"corporationID": "npcCorporations",
	} {
		if field == spec.Key {
			continue
		}
		if value, ok := input[field]; ok {
			var id int64
			if err := json.Unmarshal(value, &id); err != nil || id < 0 {
				return Record{}, errors.New("invalid transient SDE relationship")
			}
			record.Links[field] = parentTable + ":" + strconv.FormatInt(id, 10)
		}
	}
	record.Searchable = strings.TrimSpace(record.Names["en"]) != ""
	for field, excluded := range map[string]bool{"published": false, "deleted": true} {
		if data, ok := input[field]; ok {
			var value bool
			if err := json.Unmarshal(data, &value); err != nil {
				return Record{}, errors.New("invalid SDE publication flag")
			}
			if value == excluded {
				record.Searchable = false
			}
		}
	}
	return record, nil
}

func Flatten(table string, record Record, dictionary Dictionary) Document {
	spec, _ := Spec(table)
	parts := []string{"EVE " + spec.Kind + "."}
	links := map[string]string{}
	for field, ref := range record.Links {
		links[field] = ref
	}
	lookup := func(ref string) (Summary, bool) {
		parent, key, ok := strings.Cut(ref, ":")
		if !ok {
			return Summary{}, false
		}
		id, err := strconv.ParseInt(key, 10, 64)
		if err != nil {
			return Summary{}, false
		}
		summary, found := dictionary[parent][id]
		return summary, found
	}
	if group, ok := lookup(links["groupID"]); ok && links["categoryID"] == "" {
		links["categoryID"] = group.Links["categoryID"]
	}
	for _, field := range []struct{ key, label string }{
		{"groupID", "Item group"}, {"categoryID", "Item category"}, {"marketGroupID", "Market group"},
		{"factionID", "Faction"}, {"solarSystemID", "Solar system"},
		{"constellationID", "Constellation"}, {"regionID", "Region"},
		{"corporationID", "NPC corporation"},
	} {
		if parent, ok := lookup(links[field.key]); ok && parent.Names["en"] != "" {
			parts = append(parts, field.label+": "+parent.Names["en"]+".")
		}
	}
	if record.Description != "" {
		parts = append(parts, record.Description)
	}
	return Document{Names: record.Names, Context: strings.Join(parts, " ")}
}
