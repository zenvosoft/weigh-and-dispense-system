# Weigh and Dispense System

Guides operators through weighing the ingredients of a batch. It checks the lot, the booth and the scale, shows the target with its limits, prints a label for every container, and checks each label again at the mixer. It is meant for plants that weigh by recipe, such as food, feed, cosmetics and chemicals.

**Status:** version 1, checked with Go version 1.27.5 on 22 December 2026. The check built the program, ran unit tests of targets, limits, scale choice, booth and lot rules, went through a scripted scenario over HTTP (three batches from order to mixer or cancellation, with wrong lots, wet cleaning, a split over containers, content correction, a second check and void containers), stopped the program without warning and started it again. File import was tested with a real upload. No real scale, barcode scanner or label printer was connected: the scale weights in the check were made up and sent through the API. The program has not been used in production.

## Features

- Recipes with versions, scaled to the size of each batch; orders keep the recipe and tolerances they were made with
- Step-by-step page for each container: material and booth, empty container, filling, second check, label
- Refuses the wrong material, lots that are expired, blocked or in quarantine, and asks for a reason when another lot expires first
- Booth status with dry and wet cleaning, and allergens left since the last wet cleaning
- Scale checks with a test weight; a scale with an old or failed check cannot be used
- Refuses a scale that is too coarse for the tolerance or too large for the amount
- Live weight with a bar for the limits for scales that send their weights; typed weights for all others
- One ingredient can be split over several containers and lots, with the tolerance kept for the sum
- Correction of the weight for the content of each lot
- Second check by another person for materials that you mark as critical
- Labels with Code 39 barcodes for containers and lots, and a batch sheet to print
- Scan at the mixer: stops containers of other batches and, if the recipe says so, a wrong order of adding
- Stock per lot, corrections with a reason, and a list of every batch in which a lot was used
- Reports on accuracy by material and on work per person; CSV export; history of every change

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

You need Go 1.27 or later. There are no other dependencies.

```
go run .
```

Open http://localhost:8057 and create the first administrator.

## Set-up

1. Under **Settings**, enter how long a scale check and a booth cleaning stay valid.
2. Under **Booths and scales**, add the booths and record a wet cleaning of each. Then add the scales with range, division and test weight, and make the first check.
3. Add the **Materials** with tolerance, allergens and protection for the operator. Enter a reference content only for materials that are corrected by it.
4. Receive the **Lots**, one by one or from a CSV file: material, lot, kg, expiry, content, place. A supervisor releases them.
5. Add the **Recipes**: one line for each ingredient, in the order in which it goes into the mixer.
6. For a scale that sends its weights, tick the box on the scale, create an API token with the role Weighing operator under **Administration**, and let your gateway send the display about once per second.

A barcode scanner that works as a keyboard and sends Enter needs no set-up.

## Rules and formulas

- **Target:** weight in the recipe × batch size ÷ size of the recipe. **Limits:** target × (1 − tolerance below) to target × (1 + tolerance above).
- **Content:** weight of the lot = target × reference content ÷ content of the lot. A container counts as net × content of the lot ÷ reference content.
- **Several containers:** what is weighed so far is taken off the target and off both limits. The last container therefore has the full tolerance of the ingredient, and an earlier difference is balanced.
- **Too much** is always refused. **Too little** is accepted only when the operator says that another container follows.
- **Choice of scale:** the amount must not be below the smallest net weight, and the narrower side of the tolerance must be at least one division.
- **Scale check:** zero and test weight must both be within the accepted difference. A change of range, division, test weight or booth needs a new check.
- **Weight from a scale:** must be stable and not older than the number of seconds in the settings. On a connected scale, typing is refused.
- **First expired, first out:** the usable lot with the earliest last day of use comes first, lots without a date come last. The last day of use itself still counts.
- **Booth:** another material needs a cleaning. If an allergen was weighed since the last wet cleaning and the next material does not contain it, the cleaning must be wet. An unused booth must be cleaned again after the time in the settings.
- **Second check:** by a person who neither started nor weighed the container, with a scan of container and lot.
- **Void:** an operator can void a container before it is weighed, a supervisor also afterwards. The material goes back to the lot or counts as discarded.
- **Accuracy:** (weighed − target) ÷ target for each complete ingredient. The spread is the standard deviation with n − 1.
- Weights are stored in kilograms, rounded to one milligram.

All tolerances and times are starting values, not recommendations. Rules on allergens, hygiene, measuring instruments and records differ by country and product: verify them in the law that applies to you and in your own quality system.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Today | `/dashboard` | Viewer |
| Orders | `/orders` | Viewer |
| Weighing log | `/parts` | Viewer |
| Lots | `/lots` | Viewer |
| Booths and scales | `/equipment` | Viewer |
| Materials | `/materials` | Viewer |
| Recipes | `/recipes` | Viewer |
| Reports | `/reports` | Viewer |
| Settings | `/settings` | Production supervisor |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | See all pages and reports, export CSV |
| Weighing operator | Weigh, make the second check, add at the mixer, check scales, clean booths, receive lots |
| Production supervisor | Also order and cancel batches, release lots, correct stock, void weighed containers, change materials, recipes, scales, booths and settings |
| Administrator | Also manage users, tokens and backups |

## API

Create a token under **Administration** and send it as `Authorization: Bearer TOKEN`. The weight is in the unit of the scale:

```
curl -X POST http://localhost:8057/api/v1/scales/A1/weight \
  -H "Authorization: Bearer TOKEN" -H "Content-Type: application/json" \
  -d '{"value": 138.17, "stable": true}'
```

An order from the planning system:

```
{"recipe": "CAKE", "batch": "C-1", "size_kg": 50, "due": "2027-01-31"}
```

A recipe; a known code makes a new version:

```
{"code": "CAKE", "name": "Cake mix", "size_kg": 100, "sequence": true,
 "lines": [{"material": "FLOUR", "kg": 60}, {"material": "SUGAR", "kg": 40}]}
```

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/scales/{code}/weight` | Weighing operator |
| POST | `/api/v1/recipes` | Production supervisor |
| POST | `/api/v1/orders` | Production supervisor |
| GET | `/api/v1/orders/{number}` | Viewer |
| GET | `/api/v1/containers/{label}` | Viewer |
| GET | `/api/v1/stock` | Viewer |
<!-- /endpoints -->

## Limits

- The program has no driver for scales. Something must read the scale and send its weight to the API. It does not control feeders, valves or mixers.
- It is not a legal measuring system and not certified for trade. It does not replace the calibration of the scales; the check with a test weight is a daily function test.
- It is not validated for regulated production, and the second check is a record with a user name, not an electronic signature.
- It does not detect cross-contamination. The booth rules only follow what was recorded.
- The content correction does not adjust a filler or a solvent. Do that in the recipe if you need it.
- Labels are printed from the browser. There is no direct output to label printers, and lot numbers with characters outside Code 39 cannot be printed as a barcode.
- Stock covers the lots in this program only. There is no exchange with an ERP system except through the API and CSV files.
- One computer runs the program. It keeps all records in memory and in one data folder.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
