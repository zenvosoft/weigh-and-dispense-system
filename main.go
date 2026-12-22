// Command weigh-and-dispense-system guides operators through the weighing of
// the ingredients of a batch, from the lot to the mixer.
package main

import (
	"log"

	"zenvosoft.com/weigh-and-dispense-system/internal/domain"
	"zenvosoft.com/weigh-and-dispense-system/internal/handlers"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/auth"
	"zenvosoft.com/weigh-and-dispense-system/internal/platform/web"
	"zenvosoft.com/weigh-and-dispense-system/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Weigh and Dispense System",
		Tagline: "Guide operators through ingredient weighing",
		Accent:  "#a03c13",
		Port:    8057,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Weighing operator",
			auth.Supervisor: "Production supervisor",
		},
		Nav: []web.NavItem{
			{Label: "Today", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Orders", Path: "/orders", Role: auth.Viewer},
			{Label: "Weighing log", Path: "/parts", Role: auth.Viewer},
			{Label: "Lots", Path: "/lots", Role: auth.Viewer},
			{Label: "Booths and scales", Path: "/equipment", Role: auth.Viewer},
			{Label: "Materials", Path: "/materials", Role: auth.Viewer},
			{Label: "Recipes", Path: "/recipes", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Settings", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
