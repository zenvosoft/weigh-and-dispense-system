package domain

import (
	"encoding/csv"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/platform/audit"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/fault"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/store"
)

// Service is the entry point to all operations.
type Service struct {
	db        *store.DB
	log       *audit.Log
	settings  *store.Table[Settings, *Settings]
	materials *store.Table[Material, *Material]
	lots      *store.Table[Lot, *Lot]
	recipes   *store.Table[Recipe, *Recipe]
	orders    *store.Table[Order, *Order]
	booths    *store.Table[Booth, *Booth]
	scales    *store.Table[Scale, *Scale]
	checks    *store.Table[ScaleCheck, *ScaleCheck]
	parts     *store.Table[Part, *Part]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		settings:  store.NewTable[Settings](db, "settings"),
		materials: store.NewTable[Material](db, "materials"),
		lots:      store.NewTable[Lot](db, "lots"),
		recipes:   store.NewTable[Recipe](db, "recipes"),
		orders:    store.NewTable[Order](db, "orders"),
		booths:    store.NewTable[Booth](db, "booths"),
		scales:    store.NewTable[Scale](db, "scales"),
		checks:    store.NewTable[ScaleCheck](db, "scale_checks"),
		parts:     store.NewTable[Part](db, "parts"),
	}
}

func (s *Service) rules(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return defaults()
}

// Settings returns the rules of the site.
func (s *Service) Settings() (v Settings, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		v = s.rules(tx)
		return nil
	})
	return v, err
}

// SaveSettings replaces the rules of the site.
func (s *Service) SaveSettings(actor string, v Settings) error {
	return s.db.Update(func(tx *store.Tx) error {
		var err error
		if old, ok := s.settings.First(tx, nil); ok {
			v.Meta = old.Meta
			err = s.settings.Update(tx, &v)
		} else {
			err = s.settings.Insert(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", v.ID, fmt.Sprintf("scale check %d h, cleaning %d h, scale weight %d s", v.CheckHours, v.CleanHours, v.LiveSeconds))
	})
}

// SaveMaterial adds or changes a material. Orders keep the tolerances they
// were made with. Allergens are given as a list with commas.
func (s *Service) SaveMaterial(actor string, m Material, allergens string) error {
	m.Allergens = parseList(allergens)
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.materials.First(tx, func(x Material) bool { return x.ID != m.ID && same(x.Code, m.Code) }); dup {
			return fault.Invalid("code", "Material %s already exists.", m.Code)
		}
		action := "changed"
		var err error
		if m.ID == 0 {
			action, m.Active = "created", true
			err = s.materials.Insert(tx, &m)
		} else {
			old, gerr := s.materials.Get(tx, m.ID)
			if gerr != nil {
				return gerr
			}
			if r, used := s.recipes.First(tx, func(r Recipe) bool {
				return r.Active && slices.ContainsFunc(r.Lines, func(l RecipeLine) bool { return l.MaterialID == m.ID })
			}); used && !m.Active {
				return fault.Invalid("active", "Recipe %s still uses this material.", r.Code)
			}
			if l, bad := s.lots.First(tx, func(l Lot) bool { return l.MaterialID == m.ID && l.Assay == 0 && l.OnHand > grain }); bad && m.Assay > 0 {
				return fault.Invalid("assay", "Lot %s has no content yet. Enter it first.", l.Number)
			}
			m.Meta = old.Meta
			err = s.materials.Update(tx, &m)
		}
		if err != nil {
			return err
		}
		detail := fmt.Sprintf("%s, +%s/-%s %%", m.Label(), num(m.Plus), num(m.Minus))
		if m.Critical {
			detail += ", second check"
		}
		if len(m.Allergens) > 0 {
			detail += ", allergens: " + strings.Join(m.Allergens, ", ")
		}
		return s.log.Add(tx, actor, action, "material", m.ID, detail)
	})
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// Materials lists materials by code.
func (s *Service) Materials() (out []Material, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out = s.materials.List(tx, nil)
		return nil
	})
	slices.SortStableFunc(out, func(a, b Material) int { return strings.Compare(a.Code, b.Code) })
	return out, err
}

// Material returns one material.
func (s *Service) Material(id int64) (m Material, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		m, err = s.materials.Get(tx, id)
		return err
	})
	return m, err
}

// SaveLot receives a lot. The number is the one on the barcode of the
// container and must be unique.
func (s *Service) SaveLot(actor string, l Lot) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if err := s.checkLot(tx, l); err != nil {
			return err
		}
		if l.Status != LotReleased {
			l.Status = LotQuarantine
		}
		l.OnHand = l.Received
		if err := s.lots.Insert(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "received", "lot", l.ID, fmt.Sprintf("%s: %s, %s", l.Number, Weight(l.Received), l.Status))
	})
	return l.ID, err
}

func (s *Service) checkLot(tx *store.Tx, l Lot) error {
	m, err := s.materials.Get(tx, l.MaterialID)
	if err != nil || !m.Active {
		return fault.Invalid("material_id", "Choose an active material.")
	}
	if _, dup := s.lots.First(tx, func(x Lot) bool { return x.ID != l.ID && same(x.Number, l.Number) }); dup {
		return fault.Invalid("number", "Lot %s already exists.", l.Number)
	}
	if m.Assay > 0 && l.Assay <= 0 {
		return fault.Invalid("assay", "Material %s is corrected by its content. Enter the content of the lot.", m.Code)
	}
	return nil
}

// EditLot changes the description of a lot. The content can only be changed
// while nothing has been weighed from the lot.
func (s *Service) EditLot(actor string, l Lot) error {
	return s.db.Update(func(tx *store.Tx) error {
		old, err := s.lots.Get(tx, l.ID)
		if err != nil {
			return err
		}
		if l.Assay != old.Assay && s.parts.Count(tx, func(p Part) bool { return p.LotID == l.ID && p.Status != PartVoid }) > 0 {
			return fault.Invalid("assay", "Material has already been weighed with a content of %s %%.", num(old.Assay))
		}
		detail := fmt.Sprintf("expiry %s to %s, content %s to %s %%, place %s", day(old.Expiry), day(l.Expiry), num(old.Assay), num(l.Assay), l.Place)
		old.Expiry, old.Assay, old.Place = l.Expiry, l.Assay, l.Place
		if err := s.checkLot(tx, old); err != nil {
			return err
		}
		if err := s.lots.Update(tx, &old); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "lot", l.ID, detail)
	})
}

func day(t time.Time) string {
	if t.IsZero() {
		return "none"
	}
	return t.Local().Format("2006-01-02")
}

// SetLotStatus releases, blocks or puts back a lot.
func (s *Service) SetLotStatus(actor string, id int64, status, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, id)
		if err != nil {
			return err
		}
		if status != LotReleased && status != LotBlocked && status != LotQuarantine {
			return fault.Invalid("status", "Choose a state.")
		}
		if l.Status == status {
			return fault.Invalid("status", "The lot already has this state.")
		}
		if status == LotReleased && l.Expired(now()) {
			return fault.Invalid("status", "The lot expired on %s.", day(l.Expiry))
		}
		l.Status = status
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, status, "lot", id, reason)
	})
}

// CountLot corrects the stock after a count or a loss.
func (s *Service) CountLot(actor string, id int64, kg float64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		l, err := s.lots.Get(tx, id)
		if err != nil {
			return err
		}
		if kg < 0 || kg > l.Received+grain {
			return fault.Invalid("kg", "The stock must be between zero and the %s received.", Weight(l.Received))
		}
		detail := fmt.Sprintf("%s to %s: %s", Weight(l.OnHand), Weight(kg), reason)
		l.OnHand = round(kg)
		if err := s.lots.Update(tx, &l); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "counted", "lot", id, detail)
	})
}

// ImportLots reads lines "material, lot, kg, expiry, content, place". All
// lines are added, or none. New lots start in quarantine.
func (s *Service) ImportLots(actor, text string) (int, error) {
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(text, "\ufeff")))
	r.FieldsPerRecord, r.TrimLeadingSpace = -1, true
	rows, err := r.ReadAll()
	if err != nil {
		return 0, fault.Invalid("text", "The text is not valid CSV: %v", err)
	}
	n := 0
	err = s.db.Update(func(tx *store.Tx) error {
		n = 0
		for i, row := range rows {
			if i == 0 && same(row[0], "material") {
				continue
			}
			if len(row) < 3 || len(row) > 6 {
				return fault.Invalid("text", "Line %d must have three to six values: material, lot, kg, expiry, content, place.", i+1)
			}
			for len(row) < 6 {
				row = append(row, "")
			}
			for k := range row {
				row[k] = strings.TrimSpace(row[k])
			}
			m, ok := s.materials.First(tx, func(m Material) bool { return same(m.Code, row[0]) })
			if !ok {
				return fault.Invalid("text", "Line %d: there is no material %q.", i+1, row[0])
			}
			l := Lot{MaterialID: m.ID, Number: strings.ToUpper(row[1]), Place: row[5], Status: LotQuarantine}
			if l.Number == "" || len(l.Number) > 40 || len(l.Place) > 60 {
				return fault.Invalid("text", "Line %d: the lot number is missing, or a value is too long.", i+1)
			}
			if l.Received, err = strconv.ParseFloat(row[2], 64); err != nil || !(l.Received > 0 && l.Received <= 1e6) {
				return fault.Invalid("text", "Line %d: %q is not a weight in kg.", i+1, row[2])
			}
			if row[3] != "" {
				if l.Expiry, err = time.ParseInLocation("2006-01-02", row[3], time.Local); err != nil {
					return fault.Invalid("text", "Line %d: write the expiry as 2027-01-31.", i+1)
				}
			}
			if row[4] != "" {
				if l.Assay, err = strconv.ParseFloat(row[4], 64); err != nil || !(l.Assay > 0 && l.Assay <= 200) {
					return fault.Invalid("text", "Line %d: %q is not a content in percent.", i+1, row[4])
				}
			}
			if err := s.checkLot(tx, l); err != nil {
				if e, ok := fault.As(err); ok {
					return fault.Invalid("text", "Line %d: %s", i+1, e.Message)
				}
				return err
			}
			l.OnHand = l.Received
			if err := s.lots.Insert(tx, &l); err != nil {
				return err
			}
			if err := s.log.Add(tx, actor, "received", "lot", l.ID, fmt.Sprintf("%s: %s, imported", l.Number, Weight(l.Received))); err != nil {
				return err
			}
			n++
		}
		if n == 0 {
			return fault.Invalid("text", "There is no lot in the text.")
		}
		return nil
	})
	return n, err
}

// ParseRecipe reads lines "material, kg".
func (s *Service) parseRecipe(tx *store.Tx, text string) ([]RecipeLine, error) {
	var out []RecipeLine
	for i, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		code, kg, ok := strings.Cut(line, ",")
		v, err := strconv.ParseFloat(strings.TrimSpace(kg), 64)
		if !ok || err != nil || !(v >= grain && v <= 1e6) {
			return nil, fault.Invalid("lines", "Line %d must be a material code and kg, for example FLOUR, 12.5.", i+1)
		}
		m, found := s.materials.First(tx, func(m Material) bool { return m.Active && same(m.Code, code) })
		if !found {
			return nil, fault.Invalid("lines", "Line %d: there is no active material %q.", i+1, strings.TrimSpace(code))
		}
		if slices.ContainsFunc(out, func(l RecipeLine) bool { return l.MaterialID == m.ID }) {
			return nil, fault.Invalid("lines", "Line %d: %s is already in the list.", i+1, m.Code)
		}
		out = append(out, RecipeLine{MaterialID: m.ID, Kg: round(v)})
	}
	if len(out) == 0 {
		return nil, fault.Invalid("lines", "Enter at least one ingredient.")
	}
	return out, nil
}

// SaveRecipe adds or changes a recipe. A change makes a new version; orders
// keep the lines they were made with.
func (s *Service) SaveRecipe(actor string, r Recipe, lines string) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.recipes.First(tx, func(x Recipe) bool { return x.ID != r.ID && same(x.Code, r.Code) }); dup {
			return fault.Invalid("code", "Recipe %s already exists.", r.Code)
		}
		var err error
		if r.Lines, err = s.parseRecipe(tx, lines); err != nil {
			return err
		}
		sum := 0.0
		for _, l := range r.Lines {
			sum += l.Kg
		}
		if sum = round(sum); sum < r.Size*0.98 || sum > r.Size*1.02 {
			return fault.Invalid("size", "The ingredients add up to %s. The batch size must be within 2 %% of that.", Weight(sum))
		}
		action := "changed"
		if r.ID == 0 {
			action, r.Active, r.Version = "created", true, 1
			err = s.recipes.Insert(tx, &r)
		} else {
			old, gerr := s.recipes.Get(tx, r.ID)
			if gerr != nil {
				return gerr
			}
			r.Meta, r.Version = old.Meta, old.Version
			if r.Size != old.Size || r.Sequence != old.Sequence || !slices.Equal(r.Lines, old.Lines) {
				r.Version++
			}
			err = s.recipes.Update(tx, &r)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "recipe", r.ID, fmt.Sprintf("%s version %d, %s, %d ingredients", r.Code, r.Version, Weight(r.Size), len(r.Lines)))
	})
	return r.ID, err
}

// RecipeRow is a recipe with the names of its materials.
type RecipeRow struct {
	Recipe    Recipe
	Materials []Material // one per line
}

// Text returns the lines as they are typed.
func (r RecipeRow) Text() string {
	var b strings.Builder
	for i, l := range r.Recipe.Lines {
		fmt.Fprintf(&b, "%s, %s\n", r.Materials[i].Code, num(l.Kg))
	}
	return b.String()
}

// Recipes lists recipes by code.
func (s *Service) Recipes() (out []RecipeRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		for _, r := range s.recipes.List(tx, nil) {
			row := RecipeRow{Recipe: r}
			for _, l := range r.Lines {
				m, err := s.materials.Get(tx, l.MaterialID)
				if err != nil {
					return err
				}
				row.Materials = append(row.Materials, m)
			}
			out = append(out, row)
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b RecipeRow) int { return strings.Compare(a.Recipe.Code, b.Recipe.Code) })
	return out, err
}

// NewOrder orders a batch. Every line is scaled by size / recipe size.
func (s *Service) NewOrder(actor string, o Order) (Order, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		r, err := s.recipes.Get(tx, o.RecipeID)
		if err != nil || !r.Active {
			return fault.Invalid("recipe_id", "Choose an active recipe.")
		}
		if other, dup := s.orders.First(tx, func(x Order) bool { return x.Status != OrderCancelled && same(x.Batch, o.Batch) }); dup {
			return fault.Invalid("batch", "Batch %s already exists as %s.", o.Batch, other.Number())
		}
		if o.Due.Before(Day(now())) {
			return fault.Invalid("due", "The day is in the past.")
		}
		o.Recipe, o.Version, o.Sequence, o.Status, o.By, o.Lines = r.Label(), r.Version, r.Sequence, OrderOpen, actor, nil
		for _, l := range r.Lines {
			m, err := s.materials.Get(tx, l.MaterialID)
			if err != nil {
				return err
			}
			target := round(l.Kg * o.Size / r.Size)
			if target < grain {
				return fault.Invalid("size", "The batch is so small that %s would be less than one milligram.", m.Code)
			}
			o.Lines = append(o.Lines, OrderLine{MaterialID: m.ID, Target: target, Plus: m.Plus, Minus: m.Minus, Critical: m.Critical, Assay: m.Assay})
		}
		if err := s.orders.Insert(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "ordered", "order", o.ID, fmt.Sprintf("batch %s: %s of %s version %d", o.Batch, Weight(o.Size), r.Code, r.Version))
	})
	return o, err
}

// CancelOrder ends an order. Weighed containers must be voided first, so
// that somebody decides about the material in them.
func (s *Service) CancelOrder(actor string, id int64, reason string) error {
	return s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		if o.Status == OrderDone || o.Status == OrderCancelled {
			return fault.Invalid("", "The order is already closed.")
		}
		if n := s.parts.Count(tx, func(p Part) bool { return p.OrderID == id && p.Status != PartVoid }); n > 0 {
			return fault.Invalid("", "The order has %d containers. Void them first.", n)
		}
		o.Status, o.Note = OrderCancelled, strings.TrimSpace(o.Note+"\n"+reason)
		if err := s.orders.Update(tx, &o); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cancelled", "order", id, reason)
	})
}

// SaveBooth adds or changes a booth.
func (s *Service) SaveBooth(actor string, b Booth) error {
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.booths.First(tx, func(x Booth) bool { return x.ID != b.ID && same(x.Code, b.Code) }); dup {
			return fault.Invalid("code", "Booth %s already exists.", b.Code)
		}
		action := "changed"
		var err error
		if b.ID == 0 {
			action, b.Active = "created", true
			err = s.booths.Insert(tx, &b)
		} else {
			old, gerr := s.booths.Get(tx, b.ID)
			if gerr != nil {
				return gerr
			}
			if p, busy := s.openIn(tx, b.ID); busy && !b.Active {
				return fault.Invalid("active", "Container %s is still open in this booth.", p.Number())
			}
			old.Code, old.Name, old.Active = b.Code, b.Name, b.Active
			b = old
			err = s.booths.Update(tx, &b)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "booth", b.ID, b.Label())
	})
}

// openIn finds the container that is being weighed in a booth.
func (s *Service) openIn(tx *store.Tx, boothID int64) (Part, bool) {
	return s.parts.First(tx, func(p Part) bool {
		return p.BoothID == boothID && (p.Status == PartStarted || p.Status == PartTared)
	})
}

// CleanBooth records a cleaning. Only a wet one removes allergens.
func (s *Service) CleanBooth(actor string, id int64, kind string) error {
	if kind != CleanDry && kind != CleanWet {
		return fault.Invalid("kind", "Choose dry or wet.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		b, err := s.booths.Get(tx, id)
		if err != nil {
			return err
		}
		if p, busy := s.openIn(tx, id); busy {
			return fault.Invalid("", "Container %s is still open in this booth.", p.Number())
		}
		if kind == CleanDry && b.CleanedAt.IsZero() {
			return fault.Invalid("kind", "The first cleaning must be a wet one, because nothing is known about the booth.")
		}
		if b.CleanedAt, b.CleanedBy, b.CleanKind, b.MaterialID = now(), actor, kind, 0; kind == CleanWet {
			b.Residue = nil
		}
		if err := s.booths.Update(tx, &b); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "cleaned "+kind, "booth", id, b.Code)
	})
}

// SaveScale adds or changes a scale. New limits need a new check.
func (s *Service) SaveScale(actor string, v Scale) error {
	switch {
	case v.Max <= v.Min:
		return fault.Invalid("max", "The highest weight must be above the smallest.")
	case v.Division <= 0 || v.Division > v.Min+grain/2:
		return fault.Invalid("division", "The division must be above zero and not above the smallest weight.")
	case v.CheckWeight <= 0 || v.CheckWeight > v.Max:
		return fault.Invalid("check_weight", "The test weight must be above zero and within the range.")
	case v.CheckTol < v.Division/2:
		return fault.Invalid("check_tol", "The tolerance of the check cannot be finer than half a division.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		if _, dup := s.scales.First(tx, func(x Scale) bool { return x.ID != v.ID && same(x.Code, v.Code) }); dup {
			return fault.Invalid("code", "Scale %s already exists.", v.Code)
		}
		if b, err := s.booths.Get(tx, v.BoothID); err != nil || !b.Active {
			return fault.Invalid("booth_id", "Choose an active booth.")
		}
		action := "changed"
		var err error
		if v.ID == 0 {
			action, v.Active = "created", true
			err = s.scales.Insert(tx, &v)
		} else {
			old, gerr := s.scales.Get(tx, v.ID)
			if gerr != nil {
				return gerr
			}
			if p, busy := s.parts.First(tx, func(p Part) bool { return p.ScaleID == v.ID && p.Status == PartTared }); busy {
				return fault.Invalid("", "Container %s stands on this scale.", p.Number())
			}
			v.Meta, v.Live, v.LiveAt, v.LiveStable = old.Meta, old.Live, old.LiveAt, old.LiveStable
			if v.Min == old.Min && v.Max == old.Max && v.Division == old.Division && v.CheckWeight == old.CheckWeight && v.CheckTol == old.CheckTol && v.BoothID == old.BoothID {
				v.CheckedAt, v.CheckOK = old.CheckedAt, old.CheckOK
			}
			err = s.scales.Update(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "scale", v.ID, fmt.Sprintf("%s, %s to %s, division %s", v.Label(), Weight(v.Min), Weight(v.Max), Weight(v.Division)))
	})
}

// CheckScale records the check with the test weight. It passes when both
// zero and test weight are within the tolerance.
func (s *Service) CheckScale(actor string, id int64, zero, reading float64, note string) (ok bool, err error) {
	err = s.db.Update(func(tx *store.Tx) error {
		v, err := s.scales.Get(tx, id)
		if err != nil {
			return err
		}
		if !v.Active {
			return fault.Invalid("", "The scale is out of use.")
		}
		c := ScaleCheck{ScaleID: id, At: now(), By: actor, Zero: zero, Weight: v.CheckWeight, Reading: reading, Tol: v.CheckTol, Note: note}
		within := func(d float64) bool { return d <= v.CheckTol+grain/2 && d >= -v.CheckTol-grain/2 }
		c.OK = within(zero) && within(reading-v.CheckWeight)
		ok = c.OK
		v.CheckedAt, v.CheckOK = c.At, c.OK
		if err := s.checks.Insert(tx, &c); err != nil {
			return err
		}
		if err := s.scales.Update(tx, &v); err != nil {
			return err
		}
		action := "check passed"
		if !ok {
			action = "check failed"
		}
		return s.log.Add(tx, actor, action, "scale", id, fmt.Sprintf("zero %s, %s shows %s", v.Show(zero), v.Show(v.CheckWeight), v.Show(reading)))
	})
	return ok, err
}

// LiveWeight stores the weight a scale sends, in the unit of the scale. It
// is not written to the history; a weight that is used is kept with its
// container.
func (s *Service) LiveWeight(code string, value float64, stable bool) (v Scale, err error) {
	err = s.db.Update(func(tx *store.Tx) error {
		var ok bool
		if v, ok = s.scales.First(tx, func(x Scale) bool { return same(x.Code, code) }); !ok {
			return store.ErrNotFound
		}
		if !v.Active || !v.Connected {
			return fault.Invalid("", "Scale %s is not set up to send weights.", v.Code)
		}
		v.Live, v.LiveStable, v.LiveAt = v.ToKg(value), stable, now()
		return s.scales.Update(tx, &v)
	})
	return v, err
}
