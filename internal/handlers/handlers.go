// Package handlers connects HTTP routes to the weighing service.
package handlers

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/weigh-and-dispense-system/internal/domain"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/auth"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/fault"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/web"
)

type handler struct{ svc *domain.Service }

// Register adds every route of the application.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.board)
	app.Page("GET /find", auth.Viewer, h.find)

	app.Page("GET /orders", auth.Viewer, h.orderList)
	app.Page("GET /orders/new", auth.Supervisor, h.orderForm)
	app.Page("POST /orders/new", auth.Supervisor, h.orderSave)
	app.Page("GET /orders/{id}", auth.Viewer, h.orderShow)
	app.Page("GET /orders/{id}/sheet", auth.Viewer, h.orderSheet)
	app.Page("POST /orders/{id}/cancel", auth.Supervisor, h.orderCancel)
	app.Page("GET /orders/{id}/weigh/{line}", auth.Operator, h.startForm)
	app.Page("POST /orders/{id}/weigh/{line}", auth.Operator, h.start)
	app.Page("GET /orders/{id}/add", auth.Operator, h.addForm)
	app.Page("POST /orders/{id}/add", auth.Operator, h.add)

	app.Page("GET /parts", auth.Viewer, h.partList)
	app.Page("GET /parts.csv", auth.Viewer, h.partCSV)
	app.Page("GET /parts/{id}", auth.Viewer, h.partShow)
	app.Page("GET /parts/{id}/label", auth.Viewer, h.partLabel)
	app.Page("POST /parts/{id}/tare", auth.Operator, h.tare)
	app.Page("POST /parts/{id}/weigh", auth.Operator, h.weigh)
	app.Page("POST /parts/{id}/verify", auth.Operator, h.verify)
	app.Page("POST /parts/{id}/void", auth.Operator, h.void)

	app.Page("GET /lots", auth.Viewer, h.lotList)
	app.Page("GET /lots.csv", auth.Viewer, h.lotCSV)
	app.Page("GET /lots/new", auth.Operator, h.lotForm)
	app.Page("POST /lots/new", auth.Operator, h.lotSave)
	app.Page("GET /lots/import", auth.Supervisor, h.importForm)
	app.Page("POST /lots/import", auth.Supervisor, h.importSave)
	app.Page("GET /lots/{id}", auth.Viewer, h.lotShow)
	app.Page("GET /lots/{id}/label", auth.Viewer, h.lotLabel)
	app.Page("GET /lots/{id}/edit", auth.Supervisor, h.lotForm)
	app.Page("POST /lots/{id}/edit", auth.Supervisor, h.lotSave)
	app.Page("POST /lots/{id}/status", auth.Supervisor, h.lotStatus)
	app.Page("POST /lots/{id}/count", auth.Supervisor, h.lotCount)

	app.Page("GET /equipment", auth.Viewer, h.equipment)
	app.Page("GET /booths/new", auth.Supervisor, h.boothForm)
	app.Page("POST /booths/new", auth.Supervisor, h.boothSave)
	app.Page("GET /booths/{id}/edit", auth.Supervisor, h.boothForm)
	app.Page("POST /booths/{id}/edit", auth.Supervisor, h.boothSave)
	app.Page("POST /booths/{id}/clean", auth.Operator, h.boothClean)
	app.Page("GET /scales/new", auth.Supervisor, h.scaleForm)
	app.Page("POST /scales/new", auth.Supervisor, h.scaleSave)
	app.Page("GET /scales/{id}", auth.Viewer, h.scaleShow)
	app.Page("GET /scales/{id}/edit", auth.Supervisor, h.scaleForm)
	app.Page("POST /scales/{id}/edit", auth.Supervisor, h.scaleSave)
	app.Page("POST /scales/{id}/check", auth.Operator, h.scaleCheck)

	app.Page("GET /materials", auth.Viewer, h.materialList)
	app.Page("GET /materials/new", auth.Supervisor, h.materialForm)
	app.Page("POST /materials/new", auth.Supervisor, h.materialSave)
	app.Page("GET /materials/{id}/edit", auth.Supervisor, h.materialForm)
	app.Page("POST /materials/{id}/edit", auth.Supervisor, h.materialSave)

	app.Page("GET /recipes", auth.Viewer, h.recipeList)
	app.Page("GET /recipes/new", auth.Supervisor, h.recipeForm)
	app.Page("POST /recipes/new", auth.Supervisor, h.recipeSave)
	app.Page("GET /recipes/{id}", auth.Viewer, h.recipeShow)
	app.Page("GET /recipes/{id}/edit", auth.Supervisor, h.recipeForm)
	app.Page("POST /recipes/{id}/edit", auth.Supervisor, h.recipeSave)

	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /reports.csv", auth.Viewer, h.reportCSV)
	app.Page("GET /settings", auth.Supervisor, h.settingsForm)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	h.registerAPI(app)
}

// page gives templates the number formats of this program.
type page struct{}

// W prints a weight in kg or g.
func (page) W(kg float64) string { return domain.Weight(kg) }

// Off prints a difference in percent with its sign.
func (page) Off(v float64) string {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	switch {
	case s == "0.00" || s == "-0.00":
		return "0 %"
	case v > 0:
		return "+" + s + " %"
	}
	return "−" + s[1:] + " %"
}

// Inc counts lines from one.
func (page) Inc(i int) int { return i + 1 }

func orderPath(id int64) string { return fmt.Sprintf("/orders/%d", id) }
func partPath(id int64) string  { return fmt.Sprintf("/parts/%d", id) }
func lotPath(id int64) string   { return fmt.Sprintf("/lots/%d", id) }

func kilos(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	sort.Strings(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func shown(v float64) string {
	if v == 0 {
		return ""
	}
	return web.FormatFloat(v)
}

func queryID(c *web.Ctx, name string) int64 {
	id, _ := strconv.ParseInt(c.Query(name), 10, 64)
	return id
}

// editID returns the ID of the record a form edits, or 0 for a new one.
func editID(c *web.Ctx) (int64, error) {
	if c.R.PathValue("id") == "" {
		return 0, nil
	}
	return c.PathID()
}

// period reads from and to. The end day is included; without dates it
// covers the last days up to today.
func period(c *web.Ctx, days int) (f *web.Form, from, to time.Time) {
	f = web.NewForm(map[string]string{"from": c.Query("from"), "to": c.Query("to")})
	if f.Get("from") == "" {
		f.Values.Set("from", web.FormatDate(time.Now().AddDate(0, 0, 1-days)))
	}
	if f.Get("to") == "" {
		f.Values.Set("to", web.FormatDate(time.Now()))
	}
	from, to = f.Date("from", "From", true), f.Date("to", "To", true)
	if f.OK() && to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
	}
	return f, from, to.AddDate(0, 0, 1)
}

func (h *handler) board(c *web.Ctx) error {
	b, err := h.svc.Board()
	if err != nil {
		return err
	}
	return c.Render("board", "Today", struct {
		page
		domain.Board
	}{page{}, b})
}

// find opens the order, container or lot whose barcode was scanned.
func (h *handler) find(c *web.Ctx) error {
	q := strings.ToUpper(c.Query("q"))
	if p, err := h.svc.FindPart(q); err == nil {
		return c.Redirect(partPath(p.Part.ID), "", "")
	}
	if o, err := h.svc.FindOrder(q); err == nil {
		return c.Redirect(orderPath(o.Order.ID), "", "")
	}
	lots, err := h.svc.Lots(q, "", 0)
	if err != nil {
		return err
	}
	for _, l := range lots {
		if strings.EqualFold(l.Lot.Number, q) || len(lots) == 1 {
			return c.Redirect(lotPath(l.Lot.ID), "", "")
		}
	}
	return c.Redirect("/dashboard", "error", fmt.Sprintf("Nothing has the number %q.", q))
}

type reportData struct {
	page
	F     *web.Form
	R     domain.Report
	Query string
}

func (h *handler) report(c *web.Ctx) (reportData, error) {
	f, from, to := period(c, 30)
	d := reportData{F: f, Query: c.R.URL.RawQuery}
	if !f.OK() {
		return d, nil
	}
	var err error
	d.R, err = h.svc.Report(from, to)
	return d, err
}

func (h *handler) reports(c *web.Ctx) error {
	d, err := h.report(c)
	if err != nil {
		return err
	}
	if !d.F.OK() {
		return c.RenderInvalid("reports", "Reports", d)
	}
	return c.Render("reports", "Reports", d)
}

func (h *handler) reportCSV(c *web.Ctx) error {
	d, err := h.report(c)
	if err != nil {
		return err
	}
	if !d.F.OK() {
		return formFault(d.F)
	}
	pct := func(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }
	rows := make([][]string, 0, len(d.R.Materials))
	for _, m := range d.R.Materials {
		rows = append(rows, []string{m.Material.Code, m.Material.Name, strconv.Itoa(m.Containers), kilos(m.Kg), strconv.Itoa(m.Lines), pct(m.Mean), pct(m.SD), pct(m.Worst), strconv.Itoa(m.Voided), strconv.Itoa(m.NotFirstLot)})
	}
	return c.CSV("weighing-accuracy.csv", []string{"Material", "Name", "Containers", "kg", "Complete lines", "Mean difference %", "Standard deviation %", "Largest difference %", "Void containers", "Not first lot"}, rows)
}

func (h *handler) settingsForm(c *web.Ctx) error {
	v, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Settings", web.NewForm(map[string]string{"site": v.Site, "check_hours": web.IDString(v.CheckHours), "clean_hours": web.IDString(v.CleanHours),
		"live_seconds": web.IDString(v.LiveSeconds), "warn_days": strconv.FormatInt(v.WarnDays, 10)}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{
		Site:        f.Text("site", "Site", 60, false),
		CheckHours:  f.Int("check_hours", "Hours of a scale check", 1, 9000, true),
		CleanHours:  f.Int("clean_hours", "Hours of a cleaning", 1, 2000, true),
		LiveSeconds: f.Int("live_seconds", "Seconds of a scale weight", 1, 120, true),
		WarnDays:    f.Int("warn_days", "Days before expiry", 0, 730, true),
	}
	if f.OK() {
		if err := h.svc.SaveSettings(c.Actor(), v); err != nil {
			return err
		}
		return c.Redirect("/settings", "ok", "Settings saved.")
	}
	return c.RenderInvalid("settings", "Settings", f)
}
