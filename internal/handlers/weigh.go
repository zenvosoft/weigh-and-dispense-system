package handlers

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/domain"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/auth"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/fault"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/store"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/web"
)

var orderStates = []web.Option{
	{Value: "active", Label: "Not closed"}, {Value: domain.OrderOpen, Label: "Not started"}, {Value: domain.OrderWeighing, Label: "Weighing"}, {Value: domain.OrderReady, Label: "Ready for the mixer"},
	{Value: domain.OrderAdding, Label: "Being added"}, {Value: domain.OrderDone, Label: "Done"}, {Value: domain.OrderCancelled, Label: "Cancelled"},
}

func (h *handler) orderList(c *web.Ctx) error {
	rows, err := h.svc.Orders(c.Query("q"), c.Query("state"))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 25)
	return c.Render("orders", "Orders", struct {
		page
		Q, State string
		States   []web.Option
		Rows     []domain.OrderView
		Pager    web.Pager
	}{page{}, c.Query("q"), c.Query("state"), orderStates, items, pager})
}

type orderFormData struct {
	F       *web.Form
	Recipes []web.Option
}

func (h *handler) orderPage(f *web.Form) (orderFormData, error) {
	d := orderFormData{F: f}
	list, err := h.svc.Recipes()
	for _, r := range list {
		if r.Recipe.Active {
			d.Recipes = append(d.Recipes, web.Option{Value: web.IDString(r.Recipe.ID), Label: r.Recipe.Label() + ", " + domain.Weight(r.Recipe.Size)})
		}
	}
	return d, err
}

func (h *handler) orderForm(c *web.Ctx) error {
	d, err := h.orderPage(web.NewForm(map[string]string{"recipe_id": c.Query("recipe"), "due": web.FormatDate(time.Now())}))
	if err != nil {
		return err
	}
	return c.Render("order_form", "Order a batch", d)
}

func (h *handler) orderSave(c *web.Ctx) error {
	f := c.Form()
	o := domain.Order{RecipeID: f.ID("recipe_id", "Recipe", true), Batch: strings.ToUpper(f.Text("batch", "Batch number", 40, true)), Size: f.Float("size", "Batch size", 0.001, 1e6, true),
		Due: f.Date("due", "Weigh on", true), Note: f.Text("note", "Note", 300, false)}
	if f.OK() {
		saved, err := h.svc.NewOrder(c.Actor(), o)
		if err == nil {
			return c.Redirect(orderPath(saved.ID), "ok", "Order "+saved.Number()+" saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.orderPage(f)
	if err != nil {
		return err
	}
	return c.RenderInvalid("order_form", "Order a batch", d)
}

type orderData struct {
	page
	domain.OrderView
}

func (h *handler) orderView(c *web.Ctx) (orderData, error) {
	id, err := c.PathID()
	if err != nil {
		return orderData{}, err
	}
	v, err := h.svc.Order(id)
	return orderData{page{}, v}, err
}

func (h *handler) orderShow(c *web.Ctx) error {
	d, err := h.orderView(c)
	if err != nil {
		return err
	}
	return c.Render("order", d.Order.Number(), d)
}

// orderSheet is the batch sheet to print: a pick list before weighing, a
// record afterwards.
func (h *handler) orderSheet(c *web.Ctx) error {
	d, err := h.orderView(c)
	if err != nil {
		return err
	}
	bars, err := code39(d.Order.Number())
	if err != nil {
		return err
	}
	return c.Render("sheet", "Batch sheet "+d.Order.Number(), struct {
		orderData
		Bars any
	}{d, bars})
}

func (h *handler) orderCancel(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.CancelOrder(c.Actor(), id, reason); err != nil {
		return err
	}
	return c.Redirect(orderPath(id), "ok", "Order cancelled.")
}

type startData struct {
	page
	F      *web.Form
	Order  domain.Order
	V      domain.LineView
	Booths []web.Option
	Lot    domain.Lot
	HasLot bool
}

func (h *handler) startPage(c *web.Ctx, f *web.Form) (startData, error) {
	d := startData{F: f}
	v, err := h.orderView(c)
	if err != nil {
		return d, err
	}
	i, err := strconv.Atoi(c.R.PathValue("line"))
	if err != nil || i < 0 || i >= len(v.Lines) {
		return d, store.ErrNotFound
	}
	d.Order, d.V = v.Order, v.Lines[i]
	d.Lot, d.HasLot = d.V.Suggest()
	booths, _, err := h.svc.Equipment()
	for _, b := range booths {
		if !b.Booth.Active {
			continue
		}
		state := map[string]string{"clean": "clean", "used": "used for " + b.Material.Code, "dirty": "to be cleaned"}[b.State]
		d.Booths = append(d.Booths, web.Option{Value: web.IDString(b.Booth.ID), Label: b.Booth.Label() + ", " + state})
	}
	return d, err
}

func (h *handler) startForm(c *web.Ctx) error {
	last, err := h.svc.LastBooth(c.Actor())
	if err != nil {
		return err
	}
	d, err := h.startPage(c, web.NewForm(map[string]string{"booth_id": web.IDString(last)}))
	if err != nil {
		return err
	}
	if d.V.Open != 0 {
		return c.Redirect(partPath(d.V.Open), "", "")
	}
	return c.Render("start", "Weigh "+d.V.Material.Code, d)
}

func (h *handler) start(c *web.Ctx) error {
	f := c.Form()
	d, err := h.startPage(c, f)
	if err != nil {
		return err
	}
	booth, lot, reason := f.ID("booth_id", "Booth", true), f.Text("lot", "Lot", 40, true), f.Text("reason", "Reason", 200, false)
	if f.OK() {
		id, err := h.svc.Start(c.Actor(), d.Order.ID, d.V.Index, booth, lot, reason)
		if err == nil {
			return c.Redirect(partPath(id), "ok", "Right material and lot. Now the empty container.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("start", "Weigh "+d.V.Material.Code, d)
}

// gauge is the bar that shows the weight against the limits, 1000 units wide.
type gauge struct {
	Low, Band, Target, Now float64
	Text                   string
	State                  string // low, ok, high
}

func newGauge(a domain.Aim, s domain.Scale, net float64) gauge {
	top := max(a.High*1.15, 1e-9)
	x := func(v float64) float64 { return math.Round(min(max(v/top, 0), 1) * 1000) }
	g := gauge{Low: x(a.Low), Band: max(4, x(a.High)-x(a.Low)), Target: x(a.Target), Now: x(net), State: "ok"}
	switch {
	case net < a.Low-5e-7:
		g.State, g.Text = "low", "Add "+s.Show(a.Target-net)
	case net > a.High+5e-7:
		g.State, g.Text = "high", "Take out "+s.Show(net-a.Target)
	default:
		g.Text = "Within the limits"
	}
	return g
}

type partData struct {
	page
	domain.PartView
	F        *web.Form
	ScaleOpt []web.Option
	Fresh    bool // the scale sent a stable weight just now
	LiveNet  float64
	G        gauge
}

// GrossAim is what the display shows when the target is reached.
func (d partData) GrossAim() float64 { return d.Part.Tare + d.Aim.Target }

// HasLive reports whether a scale of the booth sends weights.
func (d partData) HasLive() bool {
	return slices.ContainsFunc(d.Scales, func(s domain.ScaleRow) bool { return s.Scale.Connected })
}

// VoidRole is the lowest role that may void the container now.
func (d partData) VoidRole() string {
	if d.Part.Holds() {
		return "supervisor"
	}
	return "operator"
}

func (h *handler) partPage(c *web.Ctx, id int64, f *web.Form) (partData, error) {
	d := partData{F: f}
	var err error
	if d.PartView, err = h.svc.Part(id); err != nil {
		return d, err
	}
	for _, s := range d.Scales {
		label := s.Scale.Label() + ", weights in " + s.Scale.Unit
		if s.Problem != "" {
			label += " – " + s.Problem
		} else if s.Scale.Connected {
			label += ", connected"
		}
		d.ScaleOpt = append(d.ScaleOpt, web.Option{Value: web.IDString(s.Scale.ID), Label: label})
		if f.Get("scale_id") == "" && s.Problem == "" {
			f.Values.Set("scale_id", web.IDString(s.Scale.ID))
		}
	}
	set, err := h.svc.Settings()
	if d.Scale.Connected {
		d.Fresh = d.Scale.LiveStable && time.Since(d.Scale.LiveAt) <= time.Duration(set.LiveSeconds)*time.Second
		d.LiveNet = d.Scale.Live - d.Part.Tare
	}
	net := d.LiveNet
	if d.Part.Holds() {
		net = d.Part.Net
	}
	d.G = newGauge(d.Aim, d.Scale, net)
	return d, err
}

func (h *handler) partShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	d, err := h.partPage(c, id, web.NewForm(nil))
	if err != nil {
		return err
	}
	return c.Render("part", d.Part.Number(), d)
}

// partStep runs one step of the guide and shows the page again when the
// step is refused.
func (h *handler) partStep(c *web.Ctx, done string, step func(id int64, f *web.Form) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	err = step(id, f)
	if err == nil && f.OK() {
		return c.Redirect(partPath(id), "ok", done)
	}
	if err != nil && !f.Absorb(err) {
		return err
	}
	d, err := h.partPage(c, id, f)
	if err != nil {
		return err
	}
	return c.RenderInvalid("part", d.Part.Number(), d)
}

func (h *handler) tare(c *web.Ctx) error {
	return h.partStep(c, "Tare taken. Now fill the container.", func(id int64, f *web.Form) error {
		live := f.Get("from") == "scale"
		scale, value := f.ID("scale_id", "Scale", true), f.Float("value", "Weight", 0, 1e9, !live)
		if !f.OK() {
			return nil
		}
		return h.svc.Tare(c.Actor(), id, scale, value, live)
	})
}

func (h *handler) weigh(c *web.Ctx) error {
	return h.partStep(c, "Weighed. Print the label and put it on the container.", func(id int64, f *web.Form) error {
		live := f.Get("from") == "scale"
		value := f.Float("value", "Weight", 0, 1e9, !live)
		if !f.OK() {
			return nil
		}
		return h.svc.Weigh(c.Actor(), id, value, live, f.Bool("more"))
	})
}

func (h *handler) verify(c *web.Ctx) error {
	return h.partStep(c, "Second check done.", func(id int64, f *web.Form) error {
		label, lot := f.Text("label", "Container label", 40, true), f.Text("lot", "Lot", 40, true)
		if !f.OK() {
			return nil
		}
		return h.svc.Verify(c.Actor(), id, label, lot)
	})
}

func (h *handler) void(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	reason := f.Text("reason", "Reason", 200, true)
	if !f.OK() {
		return formFault(f)
	}
	order, err := h.svc.Void(c.Actor(), id, reason, f.Bool("back"), c.User.Can(auth.Supervisor))
	if err != nil {
		return err
	}
	return c.Redirect(orderPath(order), "ok", "Container voided.")
}

type addData struct {
	orderData
	F *web.Form
}

func (h *handler) addForm(c *web.Ctx) error {
	v, err := h.orderView(c)
	if err != nil {
		return err
	}
	return c.Render("add", "Add batch "+v.Order.Batch, addData{v, web.NewForm(nil)})
}

func (h *handler) add(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	label := f.Text("label", "Container label", 40, true)
	if f.OK() {
		p, err := h.svc.Add(c.Actor(), id, label)
		if err == nil {
			return c.Redirect(orderPath(id)+"/add", "ok", p.Number()+" is right. Add it now.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	v, err := h.orderView(c)
	if err != nil {
		return err
	}
	return c.RenderInvalid("add", "Add batch "+v.Order.Batch, addData{v, f})
}

var partStates = []web.Option{
	{Value: domain.PartStarted, Label: "Tare missing"}, {Value: domain.PartTared, Label: "Being filled"}, {Value: domain.PartWeighed, Label: "Second check missing"},
	{Value: domain.PartReady, Label: "Ready"}, {Value: domain.PartAdded, Label: "Added"}, {Value: domain.PartVoid, Label: "Void"},
}

type logData struct {
	page
	F         *web.Form
	Q, State  string
	Material  int64
	Materials []domain.Material
	States    []web.Option
	Rows      []domain.PartRow
	Pager     web.Pager
	Query     string
}

func (h *handler) logRows(c *web.Ctx) (logData, error) {
	f, from, to := period(c, 30)
	d := logData{F: f, Q: c.Query("q"), State: c.Query("state"), Material: queryID(c, "material"), States: partStates, Query: c.R.URL.RawQuery}
	var err error
	if d.Materials, err = h.svc.Materials(); err != nil || !f.OK() {
		return d, err
	}
	d.Rows, err = h.svc.Parts(domain.PartFilter{Q: d.Q, MaterialID: d.Material, Status: d.State, From: from, To: to})
	return d, err
}

func (h *handler) partList(c *web.Ctx) error {
	d, err := h.logRows(c)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, d.Rows, 50)
	if !d.F.OK() {
		return c.RenderInvalid("parts", "Weighing log", d)
	}
	return c.Render("parts", "Weighing log", d)
}

func (h *handler) partCSV(c *web.Ctx) error {
	d, err := h.logRows(c)
	if err != nil {
		return err
	}
	if !d.F.OK() {
		return formFault(d.F)
	}
	stamp := func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("2006-01-02 15:04:05")
	}
	rows := make([][]string, 0, len(d.Rows))
	for _, r := range d.Rows {
		p := r.Part
		source := ""
		if !p.WeighedAt.IsZero() {
			source = map[bool]string{true: "scale", false: "typed"}[p.Live]
		}
		rows = append(rows, []string{p.Number(), r.Order.Number(), r.Order.Batch, r.Material.Code, r.Lot.Number, r.Booth.Code, r.Scale.Code, kilos(p.Tare), kilos(p.Gross), kilos(p.Net), kilos(p.Counts),
			source, p.Status, p.StartedBy, stamp(p.WeighedAt), p.WeighedBy, stamp(p.CheckedAt), p.CheckedBy, stamp(p.AddedAt), p.AddedBy, strings.TrimSpace(p.Reason + " " + p.VoidReason)})
	}
	return c.CSV("weighing-log.csv", []string{"Container", "Order", "Batch", "Material", "Lot", "Booth", "Scale", "Tare kg", "Gross kg", "Net kg", "Counts as kg", "Source", "State", "Started by", "Weighed", "Weighed by", "Checked", "Checked by", "Added", "Added by", "Remark"}, rows)
}

func (h *handler) partLabel(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Part(id)
	if err != nil {
		return err
	}
	if !v.Part.Holds() {
		return fault.Invalid("", "Only a weighed container gets a label.")
	}
	bars, err := code39(v.Part.Number())
	if err != nil {
		return err
	}
	set, err := h.svc.Settings()
	if err != nil {
		return err
	}
	lines := []string{"Batch " + v.Order.Batch + ", " + v.Order.Recipe, "Lot " + v.Lot.Number, fmt.Sprintf("Gross %s, tare %s", v.Scale.Show(v.Part.Gross), v.Scale.Show(v.Part.Tare)),
		v.Part.WeighedAt.Local().Format("2 Jan 2006 15:04") + ", " + v.Part.WeighedBy}
	if len(v.Material.Allergens) > 0 {
		lines = append(lines, "Contains: "+strings.Join(v.Material.Allergens, ", "))
	}
	if v.Material.Care != "" {
		lines = append(lines, v.Material.Care)
	}
	return c.Render("labels", "Label "+v.Part.Number(), labelPage{Back: partPath(id), Next: orderPath(v.Order.ID), Site: set.Site,
		Labels: []label{{Head: v.Material.Label(), Big: v.Scale.Show(v.Part.Net), Bars: bars, Code: v.Part.Number(), Lines: lines}}})
}
