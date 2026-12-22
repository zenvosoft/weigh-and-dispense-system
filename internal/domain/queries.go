package domain

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/platform/audit"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/store"
)

// Event is one line of the audit trail.
type Event = audit.Entry

// PartRow is a container with everything it refers to.
type PartRow struct {
	Part     Part
	Order    Order
	Material Material
	Lot      Lot
	Booth    Booth
	Scale    Scale // empty before the tare
}

func (s *Service) partRow(tx *store.Tx, p Part) (r PartRow, err error) {
	x, err := s.load(tx, p.ID)
	if err != nil {
		return r, err
	}
	r = PartRow{Part: p, Order: x.o, Material: x.m, Lot: x.l}
	if r.Booth, err = s.booths.Get(tx, p.BoothID); err != nil {
		return r, err
	}
	if p.ScaleID != 0 {
		r.Scale, err = s.scales.Get(tx, p.ScaleID)
	}
	return r, err
}

// LineView is an order line with its progress.
type LineView struct {
	Index    int
	Line     OrderLine
	Material Material
	Need     need
	Parts    []PartRow
	Lots     []Lot   // usable, first to expire first
	Stock    float64 // of these lots, at reference content
	Open     int64   // container that is being weighed
}

// Off is the difference to the target in percent.
func (l LineView) Off() float64 {
	if l.Line.Target == 0 {
		return 0
	}
	return (l.Need.Counts - l.Line.Target) / l.Line.Target * 100
}

// Short reports whether the stock is not enough for the rest of the line.
func (l LineView) Short() bool { return !l.Need.Done && l.Stock < l.Need.Left-grain/2 }

// Suggest is the lot to take, and its amount for the rest of the line.
func (l LineView) Suggest() (Lot, bool) {
	if len(l.Lots) == 0 {
		return Lot{}, false
	}
	return l.Lots[0], true
}

// OrderView is an order with all lines.
type OrderView struct {
	Order  Order
	Lines  []LineView
	Voided []PartRow
	Done   int // complete lines
	Added  int
	Total  int // containers that count
	Events []Event
}

// Percent is the share of complete lines.
func (v OrderView) Percent() float64 {
	if len(v.Lines) == 0 {
		return 0
	}
	return float64(v.Done) / float64(len(v.Lines)) * 100
}

// Short reports whether stock is missing for any line.
func (v OrderView) Short() bool { return slices.ContainsFunc(v.Lines, LineView.Short) }

func (s *Service) orderView(tx *store.Tx, o Order, history bool) (OrderView, error) {
	v := OrderView{Order: o}
	for i, l := range o.Lines {
		m, err := s.materials.Get(tx, l.MaterialID)
		if err != nil {
			return v, err
		}
		x := LineView{Index: i, Line: l, Material: m, Need: l.need(s.counts(tx, o.ID, i))}
		if x.Need.Done {
			v.Done++
		} else {
			x.Lots = s.usable(tx, m.ID)
			for _, lot := range x.Lots {
				x.Stock += lot.OnHand / factor(l.Assay, lot.Assay)
			}
		}
		v.Lines = append(v.Lines, x)
	}
	for _, p := range s.parts.List(tx, func(p Part) bool { return p.OrderID == o.ID }) {
		r, err := s.partRow(tx, p)
		if err != nil {
			return v, err
		}
		if p.Status == PartVoid {
			v.Voided = append(v.Voided, r)
			continue
		}
		x := &v.Lines[p.Line]
		x.Parts = append(x.Parts, r)
		switch p.Status {
		case PartStarted, PartTared:
			x.Open = p.ID
			continue
		case PartAdded:
			v.Added++
		}
		v.Total++
	}
	if history {
		v.Events = s.log.For(tx, "order", o.ID)
	}
	return v, nil
}

// Order returns one order.
func (s *Service) Order(id int64) (v OrderView, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, id)
		if err != nil {
			return err
		}
		v, err = s.orderView(tx, o, true)
		return err
	})
	return v, err
}

// FindOrder looks an order up by its number or batch.
func (s *Service) FindOrder(code string) (v OrderView, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		o, ok := s.orders.First(tx, func(o Order) bool { return same(o.Number(), code) })
		if !ok {
			o, ok = s.orders.First(tx, func(o Order) bool { return same(o.Batch, code) && o.Status != OrderCancelled })
		}
		if !ok {
			return store.ErrNotFound
		}
		v, err = s.orderView(tx, o, false)
		return err
	})
	return v, err
}

// Orders lists orders: those to be done by day, then closed ones, newest
// first. State is a state, active for all that are not closed, or empty.
func (s *Service) Orders(q, state string) ([]OrderView, error) {
	var out []OrderView
	q = strings.ToLower(q)
	closed := func(o Order) bool { return o.Status == OrderDone || o.Status == OrderCancelled }
	err := s.db.View(func(tx *store.Tx) error {
		for _, o := range s.orders.List(tx, func(o Order) bool {
			return (state == "" || o.Status == state || state == "active" && !closed(o)) && strings.Contains(strings.ToLower(o.Number()+" "+o.Batch+" "+o.Recipe), q)
		}) {
			v, err := s.orderView(tx, o, false)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b OrderView) int {
		x, y := closed(a.Order), closed(b.Order)
		switch {
		case x && !y:
			return 1
		case y && !x:
			return -1
		case x:
			return cmp.Compare(b.Order.ID, a.Order.ID)
		}
		return cmp.Or(a.Order.Due.Compare(b.Order.Due), cmp.Compare(a.Order.ID, b.Order.ID))
	})
	return out, err
}

// PartView is the page that guides through one container.
type PartView struct {
	PartRow
	Line     OrderLine
	Need     need
	Aim      Aim
	Scales   []ScaleRow // of the booth
	LastTare float64    // the tare of the container before on the same line
	Sticks   bool       // more is left than the chosen scale can carry
}

// Part returns one container.
func (s *Service) Part(id int64) (v PartView, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		p, err := s.parts.Get(tx, id)
		if err != nil {
			return err
		}
		if v.PartRow, err = s.partRow(tx, p); err != nil {
			return err
		}
		v.Line = v.Order.Lines[p.Line]
		counts := s.counts(tx, p.OrderID, p.Line)
		v.Need = v.Line.need(counts)
		if p.Holds() {
			counts = round(counts - p.Counts)
		}
		v.Aim = v.Line.aim(counts, v.Lot.Assay)
		v.Sticks = p.ScaleID != 0 && p.Tare+v.Aim.Low > v.Scale.Max
		for _, x := range s.scales.List(tx, func(x Scale) bool { return x.Active && x.BoothID == p.BoothID }) {
			r := s.scaleRow(tx, x)
			if r.Problem == "" {
				r.Problem = x.suits(v.Aim)
			}
			v.Scales = append(v.Scales, r)
		}
		slices.SortStableFunc(v.Scales, func(a, b ScaleRow) int { return cmp.Compare(a.Scale.Division, b.Scale.Division) })
		return nil
	})
	return v, err
}

// LastBooth is the booth in which a user started the last container.
func (s *Service) LastBooth(actor string) (id int64, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		for _, p := range s.parts.List(tx, func(p Part) bool { return p.StartedBy == actor }) {
			id = p.BoothID
		}
		return nil
	})
	return id, err
}

// FindPart looks a container up by its label.
func (s *Service) FindPart(label string) (r PartRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		p, ok := s.parts.First(tx, func(p Part) bool { return same(p.Number(), label) })
		if !ok {
			return store.ErrNotFound
		}
		r, err = s.partRow(tx, p)
		return err
	})
	return r, err
}

// PartFilter selects containers for the log.
type PartFilter struct {
	Q          string
	MaterialID int64
	LotID      int64
	Status     string
	From, To   time.Time // of the start; To is not included
}

// Parts lists containers, newest first.
func (s *Service) Parts(f PartFilter) ([]PartRow, error) {
	var out []PartRow
	q := strings.ToLower(f.Q)
	err := s.db.View(func(tx *store.Tx) error {
		for _, p := range s.parts.List(tx, func(p Part) bool {
			return (f.MaterialID == 0 || p.MaterialID == f.MaterialID) && (f.LotID == 0 || p.LotID == f.LotID) && (f.Status == "" || p.Status == f.Status) &&
				!p.StartedAt.Before(f.From) && (f.To.IsZero() || p.StartedAt.Before(f.To))
		}) {
			r, err := s.partRow(tx, p)
			if err != nil {
				return err
			}
			if strings.Contains(strings.ToLower(strings.Join([]string{p.Number(), r.Order.Batch, r.Order.Number(), r.Lot.Number, r.Material.Label(), p.StartedBy, p.WeighedBy}, " ")), q) {
				out = append(out, r)
			}
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b PartRow) int { return cmp.Compare(b.Part.ID, a.Part.ID) })
	return out, err
}

// LotRow is a lot with its material.
type LotRow struct {
	Lot      Lot
	Material Material
	Expired  bool
	Usable   bool
}

// Lots lists lots by material and expiry. State is a state of the lot, or
// usable, expired, stock for all with stock, or empty.
func (s *Service) Lots(q, state string, materialID int64) ([]LotRow, error) {
	var out []LotRow
	q = strings.ToLower(q)
	err := s.db.View(func(tx *store.Tx) error {
		at := now()
		for _, l := range s.lots.List(tx, func(l Lot) bool { return materialID == 0 || l.MaterialID == materialID }) {
			m, err := s.materials.Get(tx, l.MaterialID)
			if err != nil {
				return err
			}
			r := LotRow{l, m, l.Expired(at), l.Usable(at)}
			ok := false
			switch state {
			case "":
				ok = true
			case "stock":
				ok = l.OnHand > grain
			case "usable":
				ok = r.Usable
			case "expired":
				ok = r.Expired && l.OnHand > grain
			default:
				ok = l.Status == state
			}
			if ok && strings.Contains(strings.ToLower(l.Number+" "+m.Label()+" "+l.Place), q) {
				out = append(out, r)
			}
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b LotRow) int {
		return cmp.Or(strings.Compare(a.Material.Code, b.Material.Code), lotOrder(a.Lot, b.Lot))
	})
	return out, err
}

// LotView is the page of one lot.
type LotView struct {
	LotRow
	Used      float64 // in containers that count
	Discarded float64 // in void containers that did not go back
	Corrected float64 // by counts: on hand - (received - used - discarded)
	Parts     []PartRow
	Events    []Event
}

// Lot returns one lot with every container that was weighed from it.
func (s *Service) Lot(id int64) (v LotView, err error) {
	var l Lot
	err = s.db.View(func(tx *store.Tx) error {
		if l, err = s.lots.Get(tx, id); err != nil {
			return err
		}
		m, err := s.materials.Get(tx, l.MaterialID)
		if err != nil {
			return err
		}
		v.LotRow = LotRow{l, m, l.Expired(now()), l.Usable(now())}
		v.Events = s.log.For(tx, "lot", id)
		return nil
	})
	if err != nil {
		return v, err
	}
	if v.Parts, err = s.Parts(PartFilter{LotID: id}); err != nil {
		return v, err
	}
	for _, p := range v.Parts {
		if p.Part.Holds() {
			v.Used = round(v.Used + p.Part.Net)
		} else if p.Part.Status == PartVoid && !p.Part.Back {
			v.Discarded = round(v.Discarded + p.Part.Net)
		}
	}
	v.Corrected = round(l.OnHand - (l.Received - v.Used - v.Discarded))
	return v, nil
}

// BoothRow is a booth with what happens in it.
type BoothRow struct {
	Booth    Booth
	Material Material // weighed since the last cleaning
	Open     Part
	Busy     bool
	State    string // clean, used, dirty
}

// ScaleRow is a scale and whether it can be used.
type ScaleRow struct {
	Scale   Scale
	Booth   Booth
	Problem string
	Checks  []ScaleCheck // newest first, only on the page of the scale
}

func (s *Service) scaleRow(tx *store.Tx, v Scale) ScaleRow {
	r := ScaleRow{Scale: v, Problem: v.problem(now(), s.rules(tx).CheckHours)}
	r.Booth, _ = s.booths.Get(tx, v.BoothID)
	return r
}

// Equipment lists booths and scales by code.
func (s *Service) Equipment() (booths []BoothRow, scales []ScaleRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		set, at := s.rules(tx), now()
		for _, b := range s.booths.List(tx, nil) {
			r := BoothRow{Booth: b, State: "clean"}
			if b.MaterialID != 0 {
				r.State = "used"
				if r.Material, err = s.materials.Get(tx, b.MaterialID); err != nil {
					return err
				}
			} else if b.CleanedAt.IsZero() || at.Sub(b.CleanedAt) > time.Duration(set.CleanHours)*time.Hour {
				r.State = "dirty"
			}
			r.Open, r.Busy = s.openIn(tx, b.ID)
			booths = append(booths, r)
		}
		for _, v := range s.scales.List(tx, nil) {
			scales = append(scales, s.scaleRow(tx, v))
		}
		return nil
	})
	slices.SortStableFunc(booths, func(a, b BoothRow) int { return strings.Compare(a.Booth.Code, b.Booth.Code) })
	slices.SortStableFunc(scales, func(a, b ScaleRow) int { return strings.Compare(a.Scale.Code, b.Scale.Code) })
	return booths, scales, err
}

// Scale returns one scale with its checks.
func (s *Service) Scale(id int64) (r ScaleRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		v, err := s.scales.Get(tx, id)
		if err != nil {
			return err
		}
		r = s.scaleRow(tx, v)
		r.Checks = s.checks.List(tx, func(c ScaleCheck) bool { return c.ScaleID == id })
		slices.SortStableFunc(r.Checks, func(a, b ScaleCheck) int { return cmp.Compare(b.ID, a.ID) })
		return nil
	})
	return r, err
}

// Accuracy is how well the lines of a material were met.
type Accuracy struct {
	Material    Material
	Lines       int
	Containers  int
	Kg          float64
	Mean, SD    float64 // of the difference to the target, in percent
	Worst       float64 // largest difference, with its sign
	Voided      int
	NotFirstLot int // containers from a lot that was not the first to expire
}

// Person is the work of one user.
type Person struct {
	Name       string
	Containers int
	Kg         float64
	Voided     int
	minutes    float64
}

// Minutes is the average from the start of a container to its weight.
func (p Person) Minutes() float64 {
	if p.Containers == 0 {
		return 0
	}
	return p.minutes / float64(p.Containers)
}

// Report covers containers that were weighed in a period.
type Report struct {
	Containers int
	Kg         float64
	Typed      int // containers with a typed weight
	Voided     int
	Materials  []Accuracy
	People     []Person
}

// Report adds up containers weighed from from up to but not including to. A
// line counts for the accuracy when it is complete and its last container
// was weighed in the period.
func (s *Service) Report(from, to time.Time) (Report, error) {
	var r Report
	inside := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	err := s.db.View(func(tx *store.Tx) error {
		mats, people := map[int64]*Accuracy{}, map[string]*Person{}
		mat := func(id int64) (*Accuracy, error) {
			if mats[id] == nil {
				m, err := s.materials.Get(tx, id)
				if err != nil {
					return nil, err
				}
				mats[id] = &Accuracy{Material: m}
			}
			return mats[id], nil
		}
		type key struct {
			order int64
			line  int
		}
		last, sum := map[key]time.Time{}, map[key]float64{}
		for _, p := range s.parts.List(tx, func(p Part) bool { return !p.WeighedAt.IsZero() }) {
			if p.Holds() {
				k := key{p.OrderID, p.Line}
				sum[k] += p.Counts
				if p.WeighedAt.After(last[k]) {
					last[k] = p.WeighedAt
				}
			}
			if !inside(p.WeighedAt) {
				continue
			}
			a, err := mat(p.MaterialID)
			if err != nil {
				return err
			}
			w := people[p.WeighedBy]
			if w == nil {
				w = &Person{Name: p.WeighedBy}
				people[p.WeighedBy] = w
			}
			if p.Status == PartVoid {
				a.Voided++
				w.Voided++
				r.Voided++
				continue
			}
			a.Containers++
			a.Kg += p.Net
			w.Containers++
			w.Kg += p.Net
			w.minutes += p.WeighedAt.Sub(p.StartedAt).Minutes()
			r.Containers++
			r.Kg += p.Net
			if p.Reason != "" {
				a.NotFirstLot++
			}
			if !p.Live {
				r.Typed++
			}
		}
		offs := map[int64][]float64{}
		for k, t := range last {
			if !inside(t) {
				continue
			}
			o, err := s.orders.Get(tx, k.order)
			if err != nil {
				return err
			}
			if l := o.Lines[k.line]; l.need(sum[k]).Done {
				offs[l.MaterialID] = append(offs[l.MaterialID], (round(sum[k])-l.Target)/l.Target*100)
			}
		}
		for id, a := range mats {
			a.Lines = len(offs[id])
			a.Mean, a.SD, a.Worst = spread(offs[id])
			r.Materials = append(r.Materials, *a)
		}
		for _, w := range people {
			r.People = append(r.People, *w)
		}
		return nil
	})
	slices.SortFunc(r.Materials, func(a, b Accuracy) int { return strings.Compare(a.Material.Code, b.Material.Code) })
	slices.SortFunc(r.People, func(a, b Person) int { return strings.Compare(a.Name, b.Name) })
	return r, err
}

// spread returns mean, standard deviation (n - 1) and the value that is
// farthest from zero.
func spread(v []float64) (mean, sd, worst float64) {
	if len(v) == 0 {
		return 0, 0, 0
	}
	for _, x := range v {
		mean += x
		if math.Abs(x) > math.Abs(worst) {
			worst = x
		}
	}
	mean /= float64(len(v))
	if len(v) > 1 {
		for _, x := range v {
			sd += (x - mean) * (x - mean)
		}
		sd = math.Sqrt(sd / float64(len(v)-1))
	}
	return mean, sd, worst
}

// Board is the first page.
type Board struct {
	Orders   []OrderView
	Checks   []PartRow // waiting for a second person
	Late     int
	Ready    int
	Booths   []BoothRow
	Scales   []ScaleRow
	Expiring []LotRow
	WarnDays int64
}

// Board collects what matters now.
func (s *Service) Board() (b Board, err error) {
	set, err := s.Settings()
	if err != nil {
		return b, err
	}
	b.WarnDays = set.WarnDays
	if b.Orders, err = s.Orders("", "active"); err != nil {
		return b, err
	}
	for _, o := range b.Orders {
		if o.Order.Late(now()) {
			b.Late++
		}
		if o.Order.Status == OrderReady || o.Order.Status == OrderAdding {
			b.Ready++
		}
	}
	if b.Checks, err = s.Parts(PartFilter{Status: PartWeighed}); err != nil {
		return b, err
	}
	if b.Booths, b.Scales, err = s.Equipment(); err != nil {
		return b, err
	}
	b.Booths = slices.DeleteFunc(b.Booths, func(r BoothRow) bool { return !r.Booth.Active })
	b.Scales = slices.DeleteFunc(b.Scales, func(r ScaleRow) bool { return !r.Scale.Active })
	lots, err := s.Lots("", "stock", 0)
	limit := Day(now()).AddDate(0, 0, int(set.WarnDays))
	for _, l := range lots {
		if l.Lot.Status != LotBlocked && !l.Lot.Expiry.IsZero() && !l.Lot.Expiry.After(limit) {
			b.Expiring = append(b.Expiring, l)
		}
	}
	return b, err
}
