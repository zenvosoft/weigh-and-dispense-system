package domain

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/platform/fault"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/store"
)

// counts adds up what is weighed for a line, at reference content.
func (s *Service) counts(tx *store.Tx, orderID int64, line int) float64 {
	sum := 0.0
	for _, p := range s.parts.List(tx, func(p Part) bool { return p.OrderID == orderID && p.Line == line && p.Holds() }) {
		sum += p.Counts
	}
	return round(sum)
}

// lotOrder sorts lots by first expired, first out: the earliest expiry first,
// lots without expiry last, and the older delivery first on equal days.
func lotOrder(a, b Lot) int {
	switch {
	case a.Expiry.Equal(b.Expiry):
		return int(a.ID - b.ID)
	case a.Expiry.IsZero():
		return 1
	case b.Expiry.IsZero():
		return -1
	}
	return a.Expiry.Compare(b.Expiry)
}

func (s *Service) usable(tx *store.Tx, materialID int64) []Lot {
	at := now()
	list := s.lots.List(tx, func(l Lot) bool { return l.MaterialID == materialID && l.Usable(at) })
	slices.SortStableFunc(list, lotOrder)
	return list
}

// Start checks lot, material and booth, and opens a container. The lot is
// the number scanned from the container of the material.
func (s *Service) Start(actor string, orderID int64, line int, boothID int64, lot, reason string) (int64, error) {
	var p Part
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, orderID)
		if err != nil {
			return err
		}
		if o.Status == OrderDone || o.Status == OrderCancelled {
			return fault.Invalid("", "Nothing is weighed for this order any more.")
		}
		if line < 0 || line >= len(o.Lines) {
			return store.ErrNotFound
		}
		m, err := s.materials.Get(tx, o.Lines[line].MaterialID)
		if err != nil {
			return err
		}
		if o.Lines[line].need(s.counts(tx, o.ID, line)).Done {
			return fault.Invalid("", "%s is already complete.", m.Code)
		}
		if other, open := s.parts.First(tx, func(x Part) bool {
			return x.OrderID == o.ID && x.Line == line && (x.Status == PartStarted || x.Status == PartTared)
		}); open {
			return fault.Invalid("", "Container %s for this ingredient is still open.", other.Number())
		}
		l, ok := s.lots.First(tx, func(l Lot) bool { return same(l.Number, lot) })
		if !ok {
			return fault.Invalid("lot", "There is no lot %q.", lot)
		}
		if l.MaterialID != m.ID {
			wrong, err := s.materials.Get(tx, l.MaterialID)
			if err != nil {
				return err
			}
			return fault.Invalid("lot", "Wrong material: lot %s is %s, needed is %s.", l.Number, wrong.Label(), m.Label())
		}
		switch at := now(); {
		case l.Status != LotReleased:
			return fault.Invalid("lot", "Lot %s is not released.", l.Number)
		case l.Expired(at):
			return fault.Invalid("lot", "Lot %s expired on %s.", l.Number, day(l.Expiry))
		case l.OnHand <= grain:
			return fault.Invalid("lot", "Lot %s is used up.", l.Number)
		}
		if first := s.usable(tx, m.ID)[0]; first.ID != l.ID && lotOrder(first, l) < 0 && reason == "" {
			return fault.Invalid("reason", "Lot %s expires first (%s). Take it, or enter a reason.", first.Number, day(first.Expiry))
		}
		b, err := s.booths.Get(tx, boothID)
		if err != nil || !b.Active {
			return fault.Invalid("booth_id", "Choose a booth.")
		}
		if other, busy := s.openIn(tx, b.ID); busy {
			return fault.Invalid("booth_id", "Container %s is still open in booth %s.", other.Number(), b.Code)
		}
		if why := b.problem(m, now(), s.rules(tx).CleanHours); why != "" {
			return fault.Invalid("booth_id", "%s", why)
		}
		b.MaterialID = m.ID // from now on the booth is in use
		for _, a := range m.Allergens {
			if !slices.Contains(b.Residue, a) {
				b.Residue = append(b.Residue, a)
			}
		}
		if err := s.booths.Update(tx, &b); err != nil {
			return err
		}
		p = Part{OrderID: o.ID, Line: line, MaterialID: m.ID, LotID: l.ID, BoothID: b.ID, Status: PartStarted, Reason: reason, StartedAt: now(), StartedBy: actor}
		if err := s.parts.Insert(tx, &p); err != nil {
			return err
		}
		if o.Status == OrderOpen {
			o.Status = OrderWeighing
			if err := s.orders.Update(tx, &o); err != nil {
				return err
			}
		}
		detail := fmt.Sprintf("%s: %s, lot %s, booth %s", p.Number(), m.Code, l.Number, b.Code)
		if reason != "" {
			detail += ", not the first to expire: " + reason
		}
		return s.log.Add(tx, actor, "started container", "order", o.ID, detail)
	})
	return p.ID, err
}

// weight takes the weight for a step. Scales that are connected must
// deliver it themselves, stable and fresh.
func (s *Service) weight(tx *store.Tx, v Scale, typed float64, fromScale bool) (float64, error) {
	if !fromScale {
		if v.Connected {
			return 0, fault.Invalid("value", "Scale %s sends its weights. Take the weight from the scale.", v.Code)
		}
		return v.ToKg(typed), nil
	}
	switch age := now().Sub(v.LiveAt); {
	case !v.Connected:
		return 0, fault.Invalid("value", "Scale %s does not send weights. Type the weight.", v.Code)
	case v.LiveAt.IsZero() || age > time.Duration(s.rules(tx).LiveSeconds)*time.Second:
		return 0, fault.Invalid("value", "There is no current weight from scale %s.", v.Code)
	case !v.LiveStable:
		return 0, fault.Invalid("value", "The scale is not stable yet.")
	}
	return v.Live, nil
}

type partSet struct {
	p Part
	o Order
	m Material
	l Lot
}

func (s *Service) load(tx *store.Tx, id int64) (x partSet, err error) {
	if x.p, err = s.parts.Get(tx, id); err != nil {
		return x, err
	}
	if x.o, err = s.orders.Get(tx, x.p.OrderID); err != nil {
		return x, err
	}
	if x.m, err = s.materials.Get(tx, x.p.MaterialID); err != nil {
		return x, err
	}
	x.l, err = s.lots.Get(tx, x.p.LotID)
	return x, err
}

// suits says why a scale is wrong for the amount that is left, or "". When
// more is left than the scale can carry, it is weighed in several containers.
func (v Scale) suits(a Aim) string {
	fine := min(a.High-a.Target, a.Target-a.Low)
	switch {
	case a.High < v.Min-grain/2:
		return fmt.Sprintf("%s is less than the smallest weight of scale %s (%s). Use a finer scale.", Weight(a.Target), v.Code, Weight(v.Min))
	case fine < v.Division-grain/2:
		return fmt.Sprintf("The tolerance of %s is finer than one division of scale %s (%s). Use a finer scale.", Weight(fine), v.Code, Weight(v.Division))
	}
	return ""
}

// Tare weighs the empty container. It may be repeated until the material is
// weighed. The value is in the unit of the scale.
func (s *Service) Tare(actor string, id, scaleID int64, value float64, fromScale bool) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.load(tx, id)
		if err != nil {
			return err
		}
		if x.p.Status != PartStarted && x.p.Status != PartTared {
			return fault.Invalid("", "The container is already weighed.")
		}
		v, err := s.scales.Get(tx, scaleID)
		if err != nil || !v.Active || v.BoothID != x.p.BoothID {
			return fault.Invalid("scale_id", "Choose a scale of this booth.")
		}
		if why := v.problem(now(), s.rules(tx).CheckHours); why != "" {
			return fault.Invalid("scale_id", "%s", why)
		}
		line := x.o.Lines[x.p.Line]
		a := line.aim(s.counts(tx, x.o.ID, x.p.Line), x.l.Assay)
		if why := v.suits(a); why != "" {
			return fault.Invalid("scale_id", "%s", why)
		}
		if other, busy := s.parts.First(tx, func(p Part) bool { return p.ID != id && p.ScaleID == v.ID && p.Status == PartTared }); busy {
			return fault.Invalid("scale_id", "Container %s stands on this scale.", other.Number())
		}
		kg, err := s.weight(tx, v, value, fromScale)
		if err != nil {
			return err
		}
		if kg <= 0 || kg+v.Min > v.Max {
			return fault.Invalid("value", "A tare of %s cannot be right for scale %s.", v.Show(kg), v.Code)
		}
		x.p.Tare, x.p.ScaleID, x.p.Status, x.p.Live = kg, v.ID, PartTared, fromScale
		if err := s.parts.Update(tx, &x.p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "tared", "order", x.o.ID, fmt.Sprintf("%s: %s on %s", x.p.Number(), v.Show(kg), v.Code))
	})
}

// Weigh takes the gross weight of the filled container. Too much is always
// refused. Too little is refused unless the operator says that another
// container follows.
func (s *Service) Weigh(actor string, id int64, value float64, fromScale, more bool) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.load(tx, id)
		if err != nil {
			return err
		}
		if x.p.Status != PartTared {
			return fault.Invalid("", "Weigh the empty container first.")
		}
		v, err := s.scales.Get(tx, x.p.ScaleID)
		if err != nil {
			return err
		}
		gross, err := s.weight(tx, v, value, fromScale)
		if err != nil {
			return err
		}
		net := round(gross - x.p.Tare)
		line := x.o.Lines[x.p.Line]
		before := s.counts(tx, x.o.ID, x.p.Line)
		a := line.aim(before, x.l.Assay)
		switch {
		case gross > v.Max+grain/2:
			return fault.Invalid("value", "%s is more than scale %s can weigh.", v.Show(gross), v.Code)
		case net < v.Min-grain/2:
			return fault.Invalid("value", "A net weight of %s is less than the smallest weight of the scale (%s).", v.Show(net), v.Show(v.Min))
		case net > a.High+grain/2:
			return fault.Invalid("value", "Too much: net %s, at most %s. Take out %s.", v.Show(net), v.Show(a.High), v.Show(net-a.Target))
		case net < a.Low-grain/2 && !more:
			return fault.Invalid("value", "Too little: net %s, at least %s. Add %s, or say that another container follows.", v.Show(net), v.Show(a.Low), v.Show(a.Target-net))
		case net > x.l.OnHand+grain/2:
			return fault.Invalid("value", "Lot %s has only %s in stock. Check the lot, or have the stock corrected.", x.l.Number, Weight(x.l.OnHand))
		case x.l.Status != LotReleased:
			return fault.Invalid("", "Lot %s was blocked meanwhile. Void the container.", x.l.Number)
		}
		x.p.Gross, x.p.Net, x.p.Counts = gross, net, round(net/a.Factor)
		x.p.WeighedAt, x.p.WeighedBy, x.p.Live = now(), actor, x.p.Live && fromScale
		if x.p.Status = PartReady; line.Critical {
			x.p.Status = PartWeighed
		}
		if err := s.parts.Update(tx, &x.p); err != nil {
			return err
		}
		x.l.OnHand = max(0, round(x.l.OnHand-net))
		if err := s.lots.Update(tx, &x.l); err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, "weighed", "order", x.o.ID, fmt.Sprintf("%s: %s net %s on %s, lot %s", x.p.Number(), x.m.Code, v.Show(net), v.Code, x.l.Number)); err != nil {
			return err
		}
		return s.progress(tx, x.o)
	})
}

// progress sets the state of an order from its containers.
func (s *Service) progress(tx *store.Tx, o Order) error {
	parts := s.parts.List(tx, func(p Part) bool { return p.OrderID == o.ID && p.Status != PartVoid })
	sums := make([]float64, len(o.Lines))
	added, ready := 0, true
	for _, p := range parts {
		if p.Holds() {
			sums[p.Line] += p.Counts
		}
		if p.Status == PartAdded {
			added++
		} else if p.Status != PartReady {
			ready = false
		}
	}
	for i, l := range o.Lines {
		ready = ready && l.need(sums[i]).Done
	}
	status := OrderWeighing
	switch {
	case ready && added == len(parts):
		status = OrderDone
	case added > 0:
		status = OrderAdding
	case ready:
		status = OrderReady
	case len(parts) == 0:
		status = OrderOpen
	}
	if status == o.Status {
		return nil
	}
	if o.Status = status; status == OrderDone {
		o.DoneAt = now()
	}
	return s.orders.Update(tx, &o)
}

// Verify is the second check: another person scans container and lot.
func (s *Service) Verify(actor string, id int64, label, lot string) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.load(tx, id)
		if err != nil {
			return err
		}
		if x.p.Status != PartWeighed {
			return fault.Invalid("", "This container does not wait for a second check.")
		}
		if same(actor, x.p.WeighedBy) || same(actor, x.p.StartedBy) {
			return fault.Denied("The second check must be made by another person.")
		}
		if !same(label, x.p.Number()) {
			return fault.Invalid("label", "%q is not the label of this container.", label)
		}
		if !same(lot, x.l.Number) {
			return fault.Invalid("lot", "%q is not the lot that was weighed (%s).", lot, x.l.Number)
		}
		x.p.Status, x.p.CheckedAt, x.p.CheckedBy = PartReady, now(), actor
		if err := s.parts.Update(tx, &x.p); err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, "second check", "order", x.o.ID, fmt.Sprintf("%s: %s, lot %s, %s", x.p.Number(), x.m.Code, x.l.Number, Weight(x.p.Net))); err != nil {
			return err
		}
		return s.progress(tx, x.o)
	})
}

// Void takes a container out of the order. Anybody who weighs may give up a
// container that is not weighed yet; weighed ones need a supervisor. Material
// that went back into the lot is added to the stock again.
func (s *Service) Void(actor string, id int64, reason string, back, supervisor bool) (orderID int64, err error) {
	err = s.db.Update(func(tx *store.Tx) error {
		x, err := s.load(tx, id)
		if err != nil {
			return err
		}
		orderID = x.o.ID
		switch {
		case x.p.Status == PartVoid:
			return fault.Invalid("", "The container is already void.")
		case x.p.Status == PartAdded:
			return fault.Invalid("", "The container is already in the mixer.")
		case x.p.Holds() && !supervisor:
			return fault.Denied("Only a supervisor can void a weighed container.")
		}
		detail := x.p.Number() + ": " + reason
		if x.p.Holds() {
			if back {
				x.l.OnHand = round(x.l.OnHand + x.p.Net)
				if err := s.lots.Update(tx, &x.l); err != nil {
					return err
				}
				detail += ", " + Weight(x.p.Net) + " back to lot " + x.l.Number
			} else {
				detail += ", " + Weight(x.p.Net) + " discarded"
			}
			if err := s.log.Add(tx, actor, "voided container", "lot", x.l.ID, detail); err != nil {
				return err
			}
		}
		x.p.Status, x.p.VoidBy, x.p.VoidReason, x.p.Back = PartVoid, actor, reason, back
		if err := s.parts.Update(tx, &x.p); err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, "voided container", "order", x.o.ID, detail); err != nil {
			return err
		}
		return s.progress(tx, x.o)
	})
	return orderID, err
}

// Add is the check at the mixer: the label of each container is scanned
// before it is tipped in. Containers of other batches are refused, and so are
// later ingredients while an earlier one is missing, if the recipe says so.
func (s *Service) Add(actor string, orderID int64, label string) (Part, error) {
	var out Part
	err := s.db.Update(func(tx *store.Tx) error {
		o, err := s.orders.Get(tx, orderID)
		if err != nil {
			return err
		}
		p, ok := s.parts.First(tx, func(p Part) bool { return same(p.Number(), label) })
		if !ok {
			return fault.Invalid("label", "There is no container %q.", label)
		}
		if p.OrderID != o.ID {
			other, err := s.orders.Get(tx, p.OrderID)
			if err != nil {
				return err
			}
			return fault.Invalid("label", "Stop: container %s belongs to batch %s, not to batch %s.", p.Number(), other.Batch, o.Batch)
		}
		if o.Status != OrderReady && o.Status != OrderAdding {
			return fault.Invalid("", "The batch is not complete yet. Nothing may be added.")
		}
		switch p.Status {
		case PartAdded:
			return fault.Invalid("label", "Container %s was already added at %s.", p.Number(), p.AddedAt.Local().Format("15:04"))
		case PartReady:
		default:
			return fault.Invalid("label", "Container %s must not be used: %s.", p.Number(), strings.ToLower(p.StatusText()))
		}
		m, err := s.materials.Get(tx, p.MaterialID)
		if err != nil {
			return err
		}
		if o.Sequence {
			for i := range p.Line { // possible after a container was voided at the mixer
				if !o.Lines[i].need(s.counts(tx, o.ID, i)).Done {
					return fault.Invalid("label", "Ingredient %d is not complete any more. Weigh the missing amount first.", i+1)
				}
			}
			if first, wait := s.parts.First(tx, func(x Part) bool { return x.OrderID == o.ID && x.Line < p.Line && x.Status == PartReady }); wait {
				before, err := s.materials.Get(tx, first.MaterialID)
				if err != nil {
					return err
				}
				return fault.Invalid("label", "%s comes before %s. Add container %s first.", before.Code, m.Code, first.Number())
			}
		}
		p.Status, p.AddedAt, p.AddedBy = PartAdded, now(), actor
		if err := s.parts.Update(tx, &p); err != nil {
			return err
		}
		out = p
		if err := s.log.Add(tx, actor, "added", "order", o.ID, fmt.Sprintf("%s: %s %s", p.Number(), m.Code, Weight(p.Net))); err != nil {
			return err
		}
		return s.progress(tx, o)
	})
	return out, err
}
