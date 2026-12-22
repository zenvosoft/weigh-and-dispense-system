package domain

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func near(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Errorf("%s = %.7f, want %.7f", name, got, want)
	}
}

func TestAim(t *testing.T) {
	l := OrderLine{Target: 10, Plus: 1, Minus: 0.5}
	near(t, "low", l.Low(), 9.95)
	near(t, "high", l.High(), 10.1)

	a := l.aim(0, 0)
	near(t, "target", a.Target, 10)
	near(t, "factor without content", a.Factor, 1)

	// 6 kg are in the first container: the rest carries the whole tolerance.
	a = l.aim(6, 0)
	near(t, "rest", a.Target, 4)
	near(t, "rest low", a.Low, 3.95)
	near(t, "rest high", a.High, 4.1)

	// Reference 100 %, lot 95 %: 10 / 0.95.
	l.Assay = 100
	a = l.aim(0, 95)
	near(t, "corrected target", a.Target, 10.526316)
	near(t, "corrected low", a.Low, 10.473684)
	near(t, "corrected high", a.High, 10.631579)
	near(t, "counts again as 10", a.Target/a.Factor, 10)
}

func TestNeed(t *testing.T) {
	l := OrderLine{Target: 2, Plus: 1, Minus: 1}
	for _, x := range []struct {
		counts, left float64
		done         bool
	}{{0, 2, false}, {1.97, 0.03, false}, {1.98, 0.02, true}, {2.01, 0, true}} {
		n := l.need(x.counts)
		near(t, "left", n.Left, x.left)
		if n.Done != x.done {
			t.Errorf("%v kg: done %v", x.counts, n.Done)
		}
	}
}

func TestScaleChoice(t *testing.T) {
	floor := Scale{Code: "F", Unit: "kg", Min: 0.5, Max: 60, Division: 0.01}
	bench := Scale{Code: "B", Unit: "g", Min: 0.001, Max: 3, Division: 0.0001}
	salt := OrderLine{Target: 0.2, Plus: 1, Minus: 1}
	if why := floor.suits(salt.aim(0, 0)); !strings.Contains(why, "smallest weight") {
		t.Errorf("200 g on the floor scale: %q", why)
	}
	sugar := OrderLine{Target: 0.8, Plus: 1, Minus: 1} // 8 g is finer than 10 g
	if why := floor.suits(sugar.aim(0, 0)); !strings.Contains(why, "tolerance") {
		t.Errorf("800 g within 8 g: %q", why)
	}
	if why := bench.suits(salt.aim(0, 0)); why != "" {
		t.Errorf("200 g on the bench scale: %q", why)
	}
	if got := bench.Show(0.2); got != "200.0 g" {
		t.Errorf("shown as %q", got)
	}
	if got := floor.Show(12.5); got != "12.50 kg" {
		t.Errorf("shown as %q", got)
	}
	near(t, "grams", bench.ToKg(123.4), 0.1234)
}

func TestScaleCheckAge(t *testing.T) {
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	s := Scale{Code: "B"}
	if s.problem(at, 24) == "" {
		t.Error("a scale without a check was accepted")
	}
	s.CheckedAt, s.CheckOK = at.Add(-24*time.Hour), true
	if why := s.problem(at, 24); why != "" {
		t.Error(why)
	}
	if s.problem(at.Add(time.Minute), 24) == "" {
		t.Error("an old check was accepted")
	}
	s.CheckOK = false
	if s.problem(at, 24) == "" {
		t.Error("a failed check was accepted")
	}
}

func TestBooth(t *testing.T) {
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	milk := Material{Code: "MILK", Allergens: []string{"milk"}}
	milk.ID = 1
	choc := Material{Code: "CHOC", Allergens: []string{"milk", "soy"}}
	choc.ID = 2
	sugar := Material{Code: "SUGAR"}
	sugar.ID = 3
	b := Booth{Code: "B1"}
	if b.problem(sugar, at, 48) == "" {
		t.Error("a booth without a cleaning was accepted")
	}
	b.CleanedAt = at.Add(-time.Hour)
	if why := b.problem(milk, at, 48); why != "" {
		t.Error(why)
	}
	if b.problem(milk, at.Add(48*time.Hour), 48) == "" {
		t.Error("an old cleaning was accepted")
	}
	b.MaterialID, b.Residue = milk.ID, []string{"milk"}
	if why := b.problem(milk, at, 48); why != "" {
		t.Error("the same material goes on:", why)
	}
	if why := b.problem(choc, at, 48); !strings.Contains(why, "another material") {
		t.Errorf("dry cleaning is enough before chocolate: %q", why)
	}
	b.MaterialID = 0 // dry cleaning
	if why := b.problem(choc, at, 48); why != "" {
		t.Error(why)
	}
	if why := b.problem(sugar, at, 48); !strings.Contains(why, "wet cleaning: milk") {
		t.Errorf("milk before sugar: %q", why)
	}
}

func TestLots(t *testing.T) {
	at := time.Date(2026, 3, 10, 23, 30, 0, 0, time.Local)
	l := Lot{Status: LotReleased, OnHand: 1, Expiry: time.Date(2026, 3, 10, 0, 0, 0, 0, time.Local)}
	if !l.Usable(at) {
		t.Error("the last day of use still counts")
	}
	if l.Usable(at.Add(time.Hour)) {
		t.Error("the lot has expired at midnight")
	}
	a, b, c := Lot{Number: "none"}, Lot{Number: "late", Expiry: at.AddDate(0, 2, 0)}, Lot{Number: "soon", Expiry: at.AddDate(0, 1, 0)}
	list := []Lot{a, b, c}
	slices.SortStableFunc(list, lotOrder)
	if list[0].Number != "soon" || list[2].Number != "none" {
		t.Errorf("order %v", list)
	}
}

func TestWeightText(t *testing.T) {
	for kg, want := range map[float64]string{0: "0 kg", 0.0005: "0.5 g", 0.25: "250 g", 12.5: "12.5 kg", -0.02: "−20 g", 1: "1 kg"} {
		if got := Weight(kg); got != want {
			t.Errorf("%v: %q, want %q", kg, got, want)
		}
	}
	mean, sd, worst := spread([]float64{1, -2, 1})
	near(t, "mean", mean, 0)
	near(t, "sd", sd, math.Sqrt(3))
	near(t, "worst", worst, -2)
	if got := parseList(" Milk, soy,milk ,"); !slices.Equal(got, []string{"milk", "soy"}) {
		t.Errorf("list %v", got)
	}
}
