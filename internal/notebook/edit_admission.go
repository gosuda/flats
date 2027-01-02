package notebook

import (
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type editLimits struct {
	Pages                 int64
	BlocksPerPage         int64
	PageBytes             int64
	Text                  int64
	Code                  int64
	Alt                   int64
	Title                 int64
	Databases             int64
	RowsPerDatabase       int64
	PropertiesPerDatabase int64
	OptionsPerProperty    int64
	ViewsPerDatabase      int64
	DatabaseBytes         int64
	Cell                  int64
	Name                  int64
	URL                   int64
}

func defaultEditLimits() editLimits {
	return editLimits{
		Pages: MaxPages, BlocksPerPage: MaxBlocksPerPage, PageBytes: MaxPageBytes,
		Text: MaxRichTextCodePoints, Code: MaxCodeCodePoints, Alt: MaxAltCodePoints, Title: MaxTitleCodePoints,
		Databases: MaxDatabases, RowsPerDatabase: MaxRowsPerDatabase,
		PropertiesPerDatabase: MaxPropertiesPerDatabase, OptionsPerProperty: MaxOptionsPerProperty,
		ViewsPerDatabase: MaxViewsPerDatabase, DatabaseBytes: MaxDatabaseBytes,
		Cell: MaxCellCodePoints, Name: MaxNameCodePoints, URL: MaxURLBytes,
	}
}

type usageKey struct {
	Owner  ID
	Metric string
}
type editUsage map[usageKey]int64

func sequenceString(seq Sequence) string { return strconv.FormatUint(uint64(seq), 10) }

func (l editLimits) of(metric string) int64 {
	metric, _, _ = strings.Cut(metric, ":")
	return map[string]int64{
		"pages": l.Pages, "blocks": l.BlocksPerPage, "page_bytes": l.PageBytes,
		"text": l.Text, "code": l.Code, "alt": l.Alt, "title": l.Title,
		"language": l.Name, "url": l.URL, "url_excess": 0,
		"databases": l.Databases, "rows": l.RowsPerDatabase,
		"properties": l.PropertiesPerDatabase, "options": l.OptionsPerProperty,
		"views": l.ViewsPerDatabase, "database_bytes": l.DatabaseBytes,
		"name": l.Name, "cell": l.Cell, "cell_url": l.URL,
	}[metric]
}

// itemUsage gives the sizes of an item that have a limit of their own.
func itemUsage(record *itemRecord) map[string]int64 {
	usage := map[string]int64{}
	if record == nil {
		return usage
	}
	count := func(metric, text string) { usage[metric] = int64(utf8.RuneCountInString(text)) }
	switch data := record.Item.Data.(type) {
	case Page:
		count("title", data.Title)
	case Block:
		text := data.Content.Text
		if data.Content.Kind == Image {
			text = data.Content.Caption
		}
		usage["text"] = 0
		for _, run := range text {
			usage["text"] += int64(utf8.RuneCountInString(run.Text))
			if run.Link != nil {
				size := int64(len(run.Link.URL))
				usage["url"] = max(usage["url"], size)
				usage["url_excess"] += max(size-MaxURLBytes, 0)
			}
		}
		count("code", data.Content.Code)
		count("alt", data.Content.Alt)
		count("language", data.Content.Language)
	case Database:
		count("title", data.Title)
	case Property:
		count("name", data.Definition.Name)
	case Option:
		count("name", data.Name)
	case View:
		count("name", data.Definition.Name)
	case Row:
		for property, cell := range data.Cells {
			metric := "cell:" + string(property)
			switch value := cell.Value.(type) {
			case string:
				count(metric, value)
				if cell.Type == URLType {
					usage["cell_url:"+string(property)] = int64(len(value))
				}
			case Decimal:
				usage[metric] = int64(len(value))
			}
		}
	}
	return usage
}

// ownerUsage names the limited number that an item is part of.
func ownerUsage(record *itemRecord) usageKey {
	switch data := record.Item.Data.(type) {
	case Block:
		return usageKey{data.Page, "blocks"}
	case Database:
		return usageKey{Metric: "databases"}
	case Property:
		return usageKey{data.Database, "properties"}
	case Option:
		return usageKey{data.Property, "options"}
	case View:
		return usageKey{data.Database, "views"}
	case Row:
		return usageKey{data.Database, "rows"}
	default:
		return usageKey{Metric: "pages"}
	}
}

// itemCounts says how many items more each owner has after the steps.
func itemCounts(changed []itemStep) editUsage {
	counts := editUsage{}
	for _, step := range changed {
		if step.before != nil {
			counts[ownerUsage(step.before)]--
		}
		if step.now != nil {
			counts[ownerUsage(step.now)]++
		}
	}
	return counts
}

func (e *edit) countItems(key usageKey) (count int64, err error) {
	query := map[string]string{
		"pages":      `SELECT count(*) FROM items WHERE kind='page' AND alive=1`,
		"databases":  `SELECT count(*) FROM items WHERE kind='database' AND alive=1`,
		"blocks":     `SELECT count(*) FROM blocks m JOIN items i ON i.id=m.id WHERE m.page=? AND i.alive=1`,
		"properties": `SELECT count(*) FROM properties m JOIN items i ON i.id=m.id WHERE m.database_id=? AND i.alive=1`,
		"options":    `SELECT count(*) FROM options m JOIN items i ON i.id=m.id WHERE m.property_id=? AND i.alive=1`,
		"views":      `SELECT count(*) FROM views m JOIN items i ON i.id=m.id WHERE m.database_id=? AND i.alive=1`,
		"rows":       `SELECT count(*) FROM rows m JOIN items i ON i.id=m.id WHERE m.database_id=? AND i.alive=1`,
	}[key.Metric]
	var args []any
	if key.Owner != "" {
		args = append(args, key.Owner)
	}
	err = e.tx.QueryRowContext(e.ctx, query, args...).Scan(&count)
	return count, err
}

// checkLimits refuses what is over its limit and larger than before. It looks
// at the changed items, at their numbers, and at the content files that the
// last synchronization replaced. Everything else is as it was at the last
// check.
func (e *edit) checkLimits(changed []itemStep, replaced []string, configured *editLimits) error {
	limits := defaultEditLimits()
	if configured != nil {
		limits = *configured
	}
	check := func(owner ID, metric string, before, now int64) error {
		if err := CheckAdmission(before, now, limits.of(metric)); err != nil {
			return &editFailure{Status: "refused", Reason: "item_limit", Detail: fmt.Sprintf("%s %s: %v", owner, metric, err)}
		}
		return nil
	}
	for _, step := range changed {
		before := itemUsage(step.before)
		for metric, now := range itemUsage(step.now) {
			if err := check(step.id, metric, before[metric], now); err != nil {
				return err
			}
		}
	}
	for key, more := range itemCounts(changed) {
		if more <= 0 {
			continue
		}
		now, err := e.countItems(key)
		if err != nil {
			return err
		}
		if err := check(key.Owner, key.Metric, now-more, now); err != nil {
			return err
		}
	}
	owners := map[usageKey]bool{}
	for _, path := range replaced {
		for _, key := range bytesOwners(path) {
			owners[key] = true
		}
	}
	noted := map[usageKey][]string{}
	for path := range e.sizes {
		for _, key := range bytesOwners(path) {
			if owners[key] {
				noted[key] = append(noted[key], path)
			}
		}
	}
	for key, paths := range noted {
		before, now, err := e.contentBytes(key, paths)
		if err != nil {
			return err
		}
		if err := check(key.Owner, key.Metric, before, now); err != nil {
			return err
		}
	}
	return nil
}

// bytesOwners names the page and the database whose size a content file is
// part of. The file of the page itself does not count, and the schema of a
// database counts for the page only.
func bytesOwners(path string) []usageKey {
	parts := strings.Split(path, "/")
	if parts[0] != "pages" || parts[2] == "page.json" {
		return nil
	}
	owners := []usageKey{{ID(parts[1]), "page_bytes"}}
	if len(parts) == 6 {
		owners = append(owners, usageKey{ID(parts[3]), "database_bytes"})
	}
	return owners
}

// contentBytes adds up the content files of an owner, now and at the start of
// the action. The paths are those that the action has replaced so far.
func (e *edit) contentBytes(owner usageKey, replaced []string) (before, now int64, err error) {
	folders := contentSet{}
	for _, path := range replaced {
		if owner.Metric == "page_bytes" {
			folders[pageFolder(owner.Owner)] = true
		} else {
			folders[databaseFolder(ID(strings.Split(path, "/")[1]), owner.Owner)] = true
		}
	}
	sizes := map[string]int64{}
	for folder := range folders {
		first, end := folderRange(folder)
		err := eachRow(e.ctx, e.tx, `SELECT path,bytes FROM files WHERE path>=? AND path<?`, func(rows *sql.Rows) error {
			var path string
			var size int64
			if err := rows.Scan(&path, &size); err != nil {
				return err
			}
			if slices.Contains(bytesOwners(path), owner) {
				sizes[path] = size
				now += size
			}
			return nil
		}, first, end)
		if err != nil {
			return 0, 0, err
		}
	}
	before = now
	for _, path := range replaced {
		before += e.sizes[path] - sizes[path]
	}
	return before, now, nil
}
