package notebook

import (
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"slices"
)

// itemStates holds written items as they were before the first write. An item
// that did not exist or was deleted then has no record.
type itemStates map[ID]*itemRecord

func (s itemStates) note(id ID, before *itemRecord) {
	if _, ok := s[id]; ok {
		return
	}
	if before == nil || !before.Alive {
		s[id] = nil
		return
	}
	record := *before // the caller may still change its own
	s[id] = &record
}

// put writes an item of an edit. Every such write goes through here, because
// the checks of limits, structure and databases and the content files look
// only at what is noted here. Rollback and history write whole notebooks and
// do not use it.
func (e *edit) put(before *itemRecord, record itemRecord) error {
	if e.first == nil {
		e.first = itemStates{}
	}
	if e.held == nil {
		e.held = itemStates{}
	}
	e.first.note(record.Item.ID(), before)
	e.held.note(record.Item.ID(), before)
	return putRecord(e.ctx, e.tx, record)
}

// itemStep is an item whose content differs between two states. Before or now
// is missing if the item was not alive in that state.
type itemStep struct {
	id     ID
	before *itemRecord
	now    *itemRecord
}

func (s itemStep) states() []*itemRecord {
	return slices.DeleteFunc([]*itemRecord{s.before, s.now}, func(r *itemRecord) bool { return r == nil })
}

// changed compares noted states with the items as they are. A write that only
// raised a version, and one that a savepoint took back, leave no step.
func (e *edit) changed(states itemStates) ([]itemStep, error) {
	ids := slices.Sorted(maps.Keys(states))
	records, err := loadRecords(e.ctx, e.tx, ids)
	if err != nil {
		return nil, err
	}
	var steps []itemStep
	for _, id := range ids {
		step := itemStep{id: id, before: states[id]}
		if record, ok := records[id]; ok && record.Alive {
			step.now = &record
		}
		if step.before == nil && step.now == nil {
			continue
		}
		if step.before != nil && step.now != nil && reflect.DeepEqual(step.before.Item.Data, step.now.Item.Data) {
			continue
		}
		steps = append(steps, step)
	}
	return steps, nil
}

// startStep begins an operation, an undo component or a page recovery.
func (e *edit) startStep() { e.held = itemStates{} }

// finishStep validates what the current step changed and notes the content
// files that can differ because of it.
func (e *edit) finishStep() error {
	changed, err := e.changed(e.held)
	if err != nil {
		return err
	}
	if err := e.stampLeftBehind(changed); err != nil {
		return err
	}
	if err := e.checkTree(changed); err != nil {
		return err
	}
	if err := e.checkDatabases(changed); err != nil {
		return err
	}
	return e.noteFiles(changed)
}

func (e *edit) noteFiles(changed []itemStep) error {
	if e.files == nil {
		e.files = contentSet{}
	}
	var bodies []ID // rows that came or went
	for _, step := range changed {
		if step.id.Kind() == RowKind && (step.before == nil || step.now == nil) {
			bodies = append(bodies, step.id)
		}
		for _, state := range step.states() {
			switch data := state.Item.Data.(type) {
			case Page:
				e.files[pageFolder(step.id)+"page.json"] = true
			case Block:
				if state.inBody() {
					folder, err := e.bodyFolder(data.Page)
					if err != nil {
						return err
					}
					if folder != "" {
						e.files[folder+bodyBucket(data.Page, step.id)+".json"] = true
					}
					continue
				}
				e.files[pageFolder(data.Page)+"blocks/"+contentBucket(step.id)+".json"] = true
				if data.Content.Kind == InlineDatabase && step.changesPage() {
					e.files[databaseFolder(data.Page, data.Content.Database)] = true
				}
			default:
				if err := e.noteDatabaseFile(state); err != nil {
					return err
				}
			}
		}
	}
	return e.noteBodyFiles(bodies)
}

// changesPage reports a block that was on another page. The files of its
// database move with it, although no item of the database changed. If the
// block came or went, all these items did too and note their own files, and
// the rows those of their bodies.
func (s itemStep) changesPage() bool {
	return s.before != nil && s.now != nil && s.before.Item.Data.(Block).Page != s.now.Item.Data.(Block).Page
}

func (e *edit) noteDatabaseFile(state *itemRecord) error {
	database, err := e.dbOwner(*state)
	if err != nil {
		return err
	}
	page, err := e.databasePage(database)
	if err != nil || page == "" {
		return err
	}
	name := "schema.json"
	if state.Item.Kind() == RowKind {
		name = "rows/" + contentBucket(state.Item.ID()) + ".json"
	}
	e.files[databaseFolder(page, database)+name] = true
	return nil
}

// databasePage is the page of the block that a database names as its owner.
func (e *edit) databasePage(database ID) (ID, error) {
	var page ID
	err := e.tx.QueryRowContext(e.ctx, `SELECT b.page FROM databases d JOIN blocks b ON b.id=d.block WHERE d.id=?`, database).Scan(&page)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return page, err
}

// syncFiles brings the content files of all steps since the last time up to
// date. It keeps the size that each of them had at the start of the action,
// and names those that it replaced.
func (e *edit) syncFiles() ([]string, error) {
	// For syncContentSet no set is every file, and here it is none.
	if len(e.files) == 0 {
		return nil, nil
	}
	if e.recorded == nil {
		var err error
		if e.recorded, err = recordedFiles(e.ctx, e.tx); err != nil {
			return nil, err
		}
	}
	if e.sizes == nil {
		e.sizes = map[string]int64{}
	}
	set := e.files
	e.files = contentSet{}
	replaced, err := syncContentSet(e.ctx, e.tx, e.seq, set, e.recorded)
	if err != nil {
		return nil, err
	}
	for path, size := range replaced {
		if _, ok := e.sizes[path]; !ok {
			e.sizes[path] = size
		}
	}
	return slices.Collect(maps.Keys(replaced)), nil
}

// finishAction synchronizes the content files and checks the limits of
// everything that the action changed.
func (e *edit) finishAction(limits *editLimits) error {
	replaced, err := e.syncFiles()
	if err != nil {
		return err
	}
	changed, err := e.changed(e.first)
	if err != nil {
		return err
	}
	return e.checkLimits(changed, replaced, limits)
}

// finishComponent does the same for one component of an undo. Of the content
// files it needs the sizes from before the undo. No two components of an undo
// change the same part of an item, or add items to an owner and take others
// away. So each component is checked once, and not again with the later ones.
func (e *edit) finishComponent(limits *editLimits) error {
	if err := e.finishStep(); err != nil {
		return err
	}
	replaced, err := e.syncFiles()
	if err != nil {
		return err
	}
	changed, err := e.changed(e.held)
	if err != nil {
		return err
	}
	return e.checkLimits(changed, replaced, limits)
}
