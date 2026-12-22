// Package domain holds the rules for weighing the ingredients of a batch:
// lots, booths, scales, tolerances and the checks between them. Weights are
// kilograms. It knows nothing of HTTP.
package domain

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/platform/store"
)

// Settings are the rules of the site.
type Settings struct {
	store.Meta
	Site        string `json:"site"`
	CheckHours  int64  `json:"check_hours"`  // a scale check is valid this long
	CleanHours  int64  `json:"clean_hours"`  // an unused booth stays clean this long
	LiveSeconds int64  `json:"live_seconds"` // a weight sent by a scale is usable this long
	WarnDays    int64  `json:"warn_days"`    // lots that expire within these days are listed
}

func defaults() Settings {
	return Settings{CheckHours: 24, CleanHours: 48, LiveSeconds: 10, WarnDays: 30}
}

// Material is an ingredient.
type Material struct {
	store.Meta
	Code      string   `json:"code"`
	Name      string   `json:"name"`
	Plus      float64  `json:"plus"`      // percent above the target that is accepted
	Minus     float64  `json:"minus"`     // percent below
	Critical  bool     `json:"critical"`  // a second person checks every container
	Assay     float64  `json:"assay"`     // reference content in percent; 0 = no correction
	Allergens []string `json:"allergens"` // sorted, lower case
	Care      string   `json:"care"`      // protection for the operator
	Active    bool     `json:"active"`
}

// Label names the material in lists.
func (m Material) Label() string { return m.Code + " " + m.Name }

// States of a lot.
const (
	LotQuarantine = "quarantine"
	LotReleased   = "released"
	LotBlocked    = "blocked"
)

// Lot is a delivered lot of a material.
type Lot struct {
	store.Meta
	Number     string    `json:"number"`
	MaterialID int64     `json:"material_id"`
	Status     string    `json:"status"`
	Expiry     time.Time `json:"expiry"` // last day of use; zero = none
	Received   float64   `json:"received"`
	OnHand     float64   `json:"on_hand"`
	Assay      float64   `json:"assay"` // percent, needed when the material has a reference content
	Place      string    `json:"place"`
}

// Expired reports whether the last day of use has passed.
func (l Lot) Expired(at time.Time) bool {
	return !l.Expiry.IsZero() && !Day(at).Before(Day(l.Expiry).AddDate(0, 0, 1))
}

// Usable reports whether the lot may be weighed.
func (l Lot) Usable(at time.Time) bool {
	return l.Status == LotReleased && !l.Expired(at) && l.OnHand > grain
}

// RecipeLine is one ingredient for the batch size of the recipe.
type RecipeLine struct {
	MaterialID int64   `json:"material_id"`
	Kg         float64 `json:"kg"`
}

// Recipe is a list of ingredients in the order in which they are added.
type Recipe struct {
	store.Meta
	Code     string       `json:"code"`
	Name     string       `json:"name"`
	Size     float64      `json:"size"` // kg that the lines make
	Version  int64        `json:"version"`
	Sequence bool         `json:"sequence"` // add strictly in this order
	Lines    []RecipeLine `json:"lines"`
	Active   bool         `json:"active"`
}

// Label names the recipe in lists.
func (r Recipe) Label() string { return r.Code + " " + r.Name }

// States of an order.
const (
	OrderOpen      = "open"
	OrderWeighing  = "weighing"
	OrderReady     = "ready"  // everything is weighed and checked
	OrderAdding    = "adding" // the first container is in the mixer
	OrderDone      = "done"
	OrderCancelled = "cancelled"
)

// OrderLine is an ingredient of a batch, copied from the recipe with the
// tolerances of that day.
type OrderLine struct {
	MaterialID int64   `json:"material_id"`
	Target     float64 `json:"target"` // kg at reference content
	Plus       float64 `json:"plus"`   // percent
	Minus      float64 `json:"minus"`
	Critical   bool    `json:"critical"`
	Assay      float64 `json:"assay"`
}

// Low and High are the accepted limits of the line in kg.
func (l OrderLine) Low() float64  { return round(l.Target * (1 - l.Minus/100)) }
func (l OrderLine) High() float64 { return round(l.Target * (1 + l.Plus/100)) }

// Order is the ingredients of one batch.
type Order struct {
	store.Meta
	Batch    string      `json:"batch"`
	RecipeID int64       `json:"recipe_id"`
	Recipe   string      `json:"recipe"` // name and version when ordered
	Version  int64       `json:"version"`
	Sequence bool        `json:"sequence"`
	Size     float64     `json:"size"`
	Due      time.Time   `json:"due"`
	Lines    []OrderLine `json:"lines"`
	Status   string      `json:"status"`
	By       string      `json:"by"`
	Note     string      `json:"note"`
	DoneAt   time.Time   `json:"done_at"`
}

// Number names the order.
func (o Order) Number() string { return fmt.Sprintf("WO-%05d", o.ID) }

// StatusText is the state in words.
func (o Order) StatusText() string {
	switch o.Status {
	case OrderOpen:
		return "Not started"
	case OrderWeighing:
		return "Weighing"
	case OrderReady:
		return "Ready for the mixer"
	case OrderAdding:
		return "Being added"
	case OrderDone:
		return "Done"
	}
	return "Cancelled"
}

// Late reports whether the batch should have been weighed by now.
func (o Order) Late(at time.Time) bool {
	return (o.Status == OrderOpen || o.Status == OrderWeighing) && o.Due.Before(Day(at))
}

// Booth is a weighing room or place.
type Booth struct {
	store.Meta
	Code       string    `json:"code"`
	Name       string    `json:"name"`
	CleanedAt  time.Time `json:"cleaned_at"` // zero = never cleaned
	CleanedBy  string    `json:"cleaned_by"`
	CleanKind  string    `json:"clean_kind"`
	MaterialID int64     `json:"material_id"` // weighed since the last cleaning; 0 = nothing
	Residue    []string  `json:"residue"`     // allergens since the last wet cleaning
	Active     bool      `json:"active"`
}

// Label names the booth in lists.
func (b Booth) Label() string { return b.Code + " " + b.Name }

// Kinds of cleaning.
const (
	CleanDry = "dry"
	CleanWet = "wet"
)

// problem says why a material must not be weighed in the booth now, or "".
//
// Another material needs a cleaning in between. Allergens that the new
// material does not contain itself need a wet cleaning, because wiping and
// vacuuming leave traces.
func (b Booth) problem(m Material, at time.Time, cleanHours int64) string {
	if b.CleanedAt.IsZero() {
		return "Booth " + b.Code + " has no recorded cleaning. Clean it first."
	}
	var left []string
	for _, a := range b.Residue {
		if !slices.Contains(m.Allergens, a) {
			left = append(left, a)
		}
	}
	if len(left) > 0 {
		return "Booth " + b.Code + " needs a wet cleaning: " + strings.Join(left, ", ") + " was weighed there and " + m.Code + " does not contain it."
	}
	if b.MaterialID != 0 && b.MaterialID != m.ID {
		return "Booth " + b.Code + " was used for another material. Clean it first."
	}
	if b.MaterialID == 0 && at.Sub(b.CleanedAt) > time.Duration(cleanHours)*time.Hour {
		return fmt.Sprintf("The cleaning of booth %s is more than %d hours old. Clean it again.", b.Code, cleanHours)
	}
	return ""
}

// Scale is a balance in a booth. All weights are kg, Unit only says how the
// scale shows them.
type Scale struct {
	store.Meta
	Code        string    `json:"code"`
	Name        string    `json:"name"`
	BoothID     int64     `json:"booth_id"`
	Unit        string    `json:"unit"` // kg or g
	Min         float64   `json:"min"`  // smallest net weight
	Max         float64   `json:"max"`
	Division    float64   `json:"division"`
	CheckWeight float64   `json:"check_weight"`
	CheckTol    float64   `json:"check_tol"`
	Connected   bool      `json:"connected"` // weights come from the scale, typing is refused
	Active      bool      `json:"active"`
	CheckedAt   time.Time `json:"checked_at"`
	CheckOK     bool      `json:"check_ok"`
	Live        float64   `json:"live"`
	LiveStable  bool      `json:"live_stable"`
	LiveAt      time.Time `json:"live_at"`
}

// Label names the scale in lists.
func (s Scale) Label() string { return s.Code + " " + s.Name }

// ToKg turns a value in the unit of the scale into kg.
func (s Scale) ToKg(v float64) float64 {
	if s.Unit == "g" {
		return round(v / 1000)
	}
	return round(v)
}

// FromKg is the reverse of ToKg.
func (s Scale) FromKg(kg float64) float64 {
	if s.Unit == "g" {
		return round(kg * 1000)
	}
	return round(kg)
}

// Show prints a weight as the scale shows it.
func (s Scale) Show(kg float64) string {
	digits := 0
	for d := s.FromKg(s.Division); digits < 6 && math.Abs(d-math.Round(d)) > 1e-9; d *= 10 {
		digits++
	}
	return strconv.FormatFloat(s.FromKg(kg), 'f', digits, 64) + " " + s.Unit
}

// problem says why the scale cannot be used now, or "".
func (s Scale) problem(at time.Time, checkHours int64) string {
	switch {
	case s.CheckedAt.IsZero():
		return "Scale " + s.Code + " has not been checked yet."
	case !s.CheckOK:
		return "Scale " + s.Code + " failed its last check."
	case at.Sub(s.CheckedAt) > time.Duration(checkHours)*time.Hour:
		return fmt.Sprintf("The last check of scale %s is more than %d hours old.", s.Code, checkHours)
	}
	return ""
}

// ScaleCheck is one check with a test weight.
type ScaleCheck struct {
	store.Meta
	ScaleID int64     `json:"scale_id"`
	At      time.Time `json:"at"`
	By      string    `json:"by"`
	Zero    float64   `json:"zero"`
	Weight  float64   `json:"weight"`
	Reading float64   `json:"reading"`
	Tol     float64   `json:"tol"`
	OK      bool      `json:"ok"`
	Note    string    `json:"note"`
}

// States of a container.
const (
	PartStarted = "started" // lot and booth are checked
	PartTared   = "tared"
	PartWeighed = "weighed" // waits for the second person
	PartReady   = "ready"
	PartAdded   = "added"
	PartVoid    = "void"
)

// Part is one container with weighed material for one line of an order.
type Part struct {
	store.Meta
	OrderID    int64     `json:"order_id"`
	Line       int       `json:"line"` // index in Order.Lines
	MaterialID int64     `json:"material_id"`
	LotID      int64     `json:"lot_id"`
	BoothID    int64     `json:"booth_id"`
	ScaleID    int64     `json:"scale_id"`
	Status     string    `json:"status"`
	Reason     string    `json:"reason"` // why not the lot that expires first
	StartedAt  time.Time `json:"started_at"`
	StartedBy  string    `json:"started_by"`
	Tare       float64   `json:"tare"`
	Gross      float64   `json:"gross"`
	Net        float64   `json:"net"`
	Counts     float64   `json:"counts"` // net at reference content
	Live       bool      `json:"live"`   // both weights came from the scale
	WeighedAt  time.Time `json:"weighed_at"`
	WeighedBy  string    `json:"weighed_by"`
	CheckedAt  time.Time `json:"checked_at"`
	CheckedBy  string    `json:"checked_by"`
	AddedAt    time.Time `json:"added_at"`
	AddedBy    string    `json:"added_by"`
	VoidBy     string    `json:"void_by"`
	VoidReason string    `json:"void_reason"`
	Back       bool      `json:"back"` // the material of a void container went back into the lot
}

// Number is the label of the container.
func (p Part) Number() string { return fmt.Sprintf("WD-%06d", p.ID) }

// Holds reports whether the container counts for its line.
func (p Part) Holds() bool {
	return p.Status == PartWeighed || p.Status == PartReady || p.Status == PartAdded
}

// StatusText is the state in words.
func (p Part) StatusText() string {
	switch p.Status {
	case PartStarted:
		return "Tare missing"
	case PartTared:
		return "Being filled"
	case PartWeighed:
		return "Second check missing"
	case PartReady:
		return "Ready"
	case PartAdded:
		return "Added"
	}
	return "Void"
}

// grain is the smallest difference that counts: one milligram.
const grain = 1e-6

func round(kg float64) float64 { return math.Round(kg*1e6) / 1e6 }

// need is the state of one order line.
type need struct {
	Counts float64 // weighed so far, at reference content
	Left   float64 // to the target, not below zero
	Done   bool    // within the limits
}

func (l OrderLine) need(counts float64) need {
	counts = round(counts)
	return need{Counts: counts, Left: max(0, round(l.Target-counts)), Done: counts >= l.Low()-grain/2}
}

// factor turns kg at reference content into kg of a lot: a lot with 95 %
// needs 100/95 times as much as the reference of 100 %.
func factor(reference, lot float64) float64 {
	if reference <= 0 || lot <= 0 {
		return 1
	}
	return reference / lot
}

// Aim is what to weigh into one container, in kg of the chosen lot.
type Aim struct {
	Target, Low, High float64
	Factor            float64
}

// aim gives target and limits for the rest of a line. The limits come from
// the whole line: what earlier containers have too much or too little is
// balanced by the next one.
func (l OrderLine) aim(counts, lotAssay float64) Aim {
	f := factor(l.Assay, lotAssay)
	return Aim{Target: round(max(0, l.Target-counts) * f), Low: round(max(0, l.Low()-counts) * f), High: round(max(0, l.High()-counts) * f), Factor: f}
}

func parseList(text string) []string {
	var out []string
	for _, a := range strings.Split(text, ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return out
}

// Weight prints kg, or g below one kilogram.
func Weight(kg float64) string {
	sign := ""
	if kg = round(kg); kg < 0 {
		sign, kg = "−", -kg
	}
	if kg > 0 && kg < 1 {
		return sign + strconv.FormatFloat(math.Round(kg*1e6)/1e3, 'f', -1, 64) + " g"
	}
	return sign + strconv.FormatFloat(math.Round(kg*1e4)/1e4, 'f', -1, 64) + " kg"
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }

func now() time.Time { return time.Now().UTC() }

// Day is midnight of the local day that contains t.
func Day(t time.Time) time.Time {
	l := t.Local()
	return time.Date(l.Year(), l.Month(), l.Day(), 0, 0, 0, 0, time.Local)
}
