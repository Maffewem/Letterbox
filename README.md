<p align="center"><img src="static/icons/icon.svg" alt="" width="96"></p>

# Letterbox

*Where your post ends up.* A self-hosted, paperless-ngx-style document manager built for UK households, with one goal:
**get to the point where you can safely shred the paper.**

Scan or upload a letter and Letterbox reads it, fills in the details (sender, date, type, amount, tax year), files it,
keeps it searchable, and tells you when the paper original is genuinely safe to shred. It is one small Go program
(a ~12 MB static binary) with no cloud service and no subscription. Your documents stay on your own machine.

<p align="center">
  <img src="docs/home.png" alt="Home: today's best next action, shred day and backup status" width="760">
</p>

## What it does

| | |
|---|---|
| **Today card** | One best next action on Home: documents to check, things due this week, items to keep or archive, paper ready to shred, or "All clear". |
| **Reads UK paperwork** | Day-first dates, 6 Apr to 5 Apr tax years, £ amounts, NI number / UTR / VAT / sort code / postcode detection, 26+ document types and the usual senders (HMRC, DVLA, councils, banks, utilities, insurers). |
| **One-tap review** | Each field shows *found* or *check*. Tap **Looks right**, or swipe right on a phone. Swipe left to edit. |
| **Phone camera scan** | Live camera with a green outline when the page is in view, flattens it to a straight A4 sheet, lets you rotate and reorder pages, and assembles one PDF after you approve it. |
| **Shred day** | Paper is only "ready" when it is scanned, **you** checked it, a backup made after it exists, and the type is safe to destroy (and the cloud copy has arrived, if you use one). Wills, passports and similar are never offered. |
| **ID documents** | Passport, driving licence, BRP / eVisa and ID cards are recognised, their expiry date becomes a reminder up to six months ahead, and their numbers are tagged Sensitive. |
| **Collections** | Group everything that belongs together (house purchase, car, insurance claim). A document can be in several. Each collection has its own page, a combined zip download and a "review these" button. |
| **Zip import** | Upload a zip and Letterbox unpacks and files every document, then **holds the batch apart** from your library until you press *Finished sorting*. |
| **Review later** | Set a date to decide "do I still need this?", then keep or archive. Archiving hides, it never deletes. |
| **Search** | Full-text search with suggestions for senders, tags and types. Press `/` or ⌘K for the command bar (search plus actions such as *Back up now*). |
| **Rules** | "If it mentions *Barclays* then tag *Banking*". Learns from corrections. |
| **Backups and cloud copy** | One-click zip backups, a readable mirror folder, and an optional rclone sidecar that uploads to OneDrive, Google Drive, Dropbox or S3. |
| **Email-in** | Forward a bill to a dedicated mailbox and Letterbox files the attachment. |

<table>
<tr>
<td><img src="docs/documents.png" alt="Documents list with filters" width="400"></td>
<td><img src="docs/shred.png" alt="Paper page: which originals are safe to shred" width="400"></td>
</tr>
<tr>
<td align="center">Documents: filter by type, sender, tag, tax year</td>
<td align="center">Paper: the shred verdict for every original</td>
</tr>
</table>

<table>
<tr>
<td><img src="docs/phone-home.png" alt="Phone home screen" width="240"></td>
<td><img src="docs/phone-review.png" alt="Phone review step with found and check chips" width="240"></td>
<td><img src="docs/passport.png" alt="A passport with its expiry reminder and keep-the-original notice" width="400"></td>
</tr>
<tr>
<td align="center">Phone</td>
<td align="center">Review in one tap</td>
<td align="center">ID documents: keep the original, expiry tracked</td>
</tr>
</table>

*Screenshots use made-up sample documents.*

## Quick start

### Docker (recommended)

```bash
cp .env.example .env && nano .env      # set UKDOCS_PASSWORD
UID=$(id -u) GID=$(id -g) docker compose up -d --build
# open http://127.0.0.1:8000. Documents live in ./data (drop scans into ./data/consume)
```
The image is a static Go binary plus poppler (PDF text and thumbnails) and Tesseract (OCR). It runs unprivileged on a
read-only filesystem with a 768 MB / 1.5 CPU ceiling and is published to this machine only. Idle use is roughly 20 MB of RAM.

### From source

Needs Go 1.22 or newer. For PDFs install poppler (`brew install poppler` / `apt install poppler-utils`); for searching
scans and photos install Tesseract (`brew install tesseract` / `apt install tesseract-ocr`). Both are optional but recommended.

```bash
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o letterbox .
UKDOCS_DATA=~/LetterboxData UKDOCS_PASSWORD='choose-one' ./letterbox
# open http://127.0.0.1:8000
```

**Keep `/data` on a permanent volume.** Everything you store lives there. If you run the image with something other than the
provided compose file, mount a named volume or a host folder on it (for example `letterbox-data:/data`). Without one, a
redeploy starts with an empty library. Letterbox checks this when it runs in a container and shows a warning on every page,
and in its log, if the data folder is not on a permanent volume.

## Settings

All settings are environment variables (see `.env.example`).

| Setting | Meaning |
|---|---|
| `UKDOCS_DATA` | Where documents and the database live (default `./data`) |
| `UKDOCS_PASSWORD` | The password for the sign-in page until you create accounts (see "Households and accounts"). **Set this**: the library holds NI numbers, bank details and ID. |
| `UKDOCS_KEY` or `UKDOCS_KEY_FILE` | Encrypts stored files and backups (see "Encryption"). **Lose this key and the documents are gone.** |
| `UKDOCS_TLS_CERT` / `UKDOCS_TLS_KEY` | Certificate and key files, if Letterbox should serve HTTPS itself |
| `UKDOCS_TLS_PQ_ONLY` | `1` refuses browsers without post-quantum key exchange |
| `UKDOCS_ADDR` | Listen address, default `:8000`. Put it behind HTTPS (Tailscale, Caddy, a tunnel) before exposing it beyond your home. |
| `UKDOCS_OCR_LANG` | Tesseract language (default `eng`; `eng+cym` for Welsh) |
| `UKDOCS_BACKUP_KEEP` | How many backups to keep on the server (default 7) |
| `UKDOCS_BACKUP_COPY_DIR` / `UKDOCS_BACKUP_COPY_KEEP` | Also copy each backup here (another drive, a NAS); how many to keep there (default 30) |
| `UKDOCS_MIRROR_DIR` | Write every document as a plain readable file here (e.g. inside OneDrive or iCloud Drive) |
| `UKDOCS_CLOUD_STATUS_FILE` | Written by the rclone sidecar; makes "ready to shred" wait for the cloud |
| `UKDOCS_IMAP_*` | Email-in (see below) |
| `UKDOCS_UPDATE_CHECK` | `0` stops the daily check for a newer version |
| `UKDOCS_WATCH` | Watch `<data>/consume/` for dropped files (on by default; `0` turns it off) |

Add documents by drag-and-drop, the Upload button, the phone camera, email, or by dropping files in `<data>/consume/`
(point your scanner's "scan to folder" at it).

Uploads return as soon as the files have arrived. Letterbox then reads them in the background, four at a time, and the progress box shows each file's stage (waiting, reading the text, filing, added) with a timer. You can carry on using the app, or reload the page, and the progress is still there.

**Skim first, then read properly.** A new document is skimmed in seconds (a PDF's text layer, plus a quick low-resolution OCR of
the first scanned page), which is enough to file it, name the sender, and read the date and amount. Letterbox then reads it again
in full resolution in the background, one document at a time and only while no upload is being read, and updates the text,
search index and details. Details you have already edited are left alone. Documents still being read show a **Reading…** tag.

**Amounts.** Letterbox scores every £ figure by the words beside it and the kind of document (the net pay on a payslip, the closing
balance on a statement, the monthly payment on a finance agreement, "amount due" on a bill) and ignores credit limits, deposits,
VAT lines and small print. If nothing clearly marks one figure as the amount it leaves the field empty. The other figures it found
appear under the Amount box in the document view, one tap to use.

## What's UK-specific

* **Dates** read day-first (03/04/2025 = 3 April); "3rd March 2026" style too.
* **Tax year** 6 April to 5 April (`2025/26`), only on papers about money (pay, tax, banking, bills, invoices, insurance, pensions), including P60/P45/SA302 "tax year to 5 April 2025" wording.
* **£ amounts**, preferring "total / amount due / payable".
* **UK identifiers**: postcodes, VAT, company numbers, NI numbers (validated prefixes), UTR, sort codes/IBAN, passport, driving licence and BRP numbers. The sensitive ones are *flagged and auto-tagged "Sensitive"*, not copied into separate fields.
* **Correspondents** auto-detected: HMRC, DVLA/DVSA, DWP, NHS, Land Registry, TV Licensing, councils, big banks, energy/water/telecom, insurers, pension providers.
* **Document types**: P60, P45, payslip, council tax, utility bill, MOT, V5C, will/LPA, title deeds, tenancy, EPC, passport, driving licence, BRP/eVisa and more.
* **Due and expiry dates** (MOT, insurance renewal, payment due, ID expiry) feed a "Coming up" list.
* **Accountant CSV** per tax year.

## iPhone photos and duplicates

HEIC/HEIF photos are accepted and stored as JPEG (using `libheif-tools` in the container, `sips` on a Mac).
If a new document looks like one you already have (same wording, or the same sender, date, amount and type), the upload
box and the document view say it may be a copy. Nothing is removed for you.

## A separate library for each person

Accounts keep documents private within one copy. For complete separation, run one copy per person, each with its own volume, port and password:

```bash
docker run -d --name letterbox-sam -p 8001:8000 -e UKDOCS_PASSWORD='choose-a-password' -v letterbox-sam:/data letterbox
```

## Collections and zip import

<p align="center"><img src="docs/collections.png" alt="Collections page with an import batch waiting to be sorted" width="700"></p>

**Collections** group documents that belong together, such as *House purchase*, *Car* or *Insurance claim*. Make one on the
Collections page, or select documents in the list and type a collection name under **Add to collection** (it is created if it
doesn't exist). A document can be in several collections, and its drawer shows and edits them. Opening a collection shows
just its documents, with **Review these**, **Download all (zip)** and rename/remove buttons. Removing a collection never
deletes documents.

**Zip import.** Upload (or drag in) a `.zip` of scans and Letterbox files every PDF, image and text file inside it, including
those in sub-folders. The documents go into an *import batch* shown under **To sort**. While a batch is unsorted its documents:
* stay out of your Documents list, the *To review* count and the shred list,
* can still be found by search, and are marked **Held**,
* can be reviewed, tagged and added to collections from the batch page.

When you're done, press **Finished sorting** and the documents join your library, still marked to review. Files that can't be
filed (unsupported types, a zip inside a zip, password-protected or damaged entries) are listed after the import, never dropped
silently. Documents you already have are not added twice. Limits: 1,000 files per zip, 150 MB per file, 2 GB in total.

Tags still exist too: use them for light labels (*Sensitive*, *Banking*), and collections for "everything about X".

**Drag and drop into a collection.** Drag files onto a collection card on the Collections page, or anywhere on an open
collection's page, and they are read and filed straight into it. A zip dropped this way is unpacked into the collection
rather than held as a separate import batch. A file you already have is not stored twice, but is added to the collection.

**Suggestions.** Letterbox offers a collection when documents share something specific: a number plate, a labelled property
address, or a policy, agreement or claim number. It also offers one for a single finance agreement, mortgage, tenancy or V5C.
You can rename it, and choose whether future matches are added automatically. Documents that fit a collection you already have
are offered to it. The same company alone is never a reason. If you say no, or take a document out, it does not ask again.

## Rules: auto-tag and group

**Rules** tab: "if a document mentions *Barclays* or *Barclaycard* then add tag *Banking*, set sender *Barclays*".
Whole-word, case-insensitive, any/all keywords. Runs on every new document; "Apply to existing" previews first
(tags are added; sender/type are only filled in where empty).
A rule can also **file the document in a collection**, creating it the first time: for example "mentions *hire purchase*
or *AB12 CDE*" then file in *Car*. Rules only ever add documents to collections, never remove them.

## Phone / camera
Tap **Scan**. With a secure (https) address the live camera opens: hold the phone over a page and a **green outline** appears when the whole page is in view, steady, bright and sharp. It then captures by itself (or tap the round button), flattens the page to a straight A4 sheet and cuts the desk away. Swap in the next page, and so on. Tap **Done** to see your pages: rotate, reorder or remove any of them. **Review & save** shows each page full size and only saves once you tick that every page is complete and readable. That tick also records the scan as checked, which counts towards "safe to shred". Pages are assembled into one PDF.

- **https is required for the live camera** (browsers only allow it on secure addresses). Over plain `http://` on your network the Scan button falls back to your phone's normal camera, one photo per page, and Letterbox still straightens and crops each photo, just without the live outline. Easy ways to get https: Tailscale (`tailscale serve`) or a Caddy reverse proxy.
- The page is found by its four straight edges, not by brightness, so a shadow across it or a pale desk is normally fine. White paper on a pure white surface, where the edge can't be seen, is still hit and miss: Letterbox says it can't see every edge rather than guessing. You can always tap the button to take the photo anyway.
- **If the live camera struggles on an iPhone or iPad**, tap **Use the iPhone scanner**. Scan with the Files app (••• > Scan Documents), save, come back and choose the scan. Its pages join the same tray, with the same rotate, reorder and check steps, and nothing is stored until you save. Up to 40 pages at a time.
- **Passports and driving licences** are found the same way, either way up. Use a plain surface that isn't white: their pale edges are hard to see on one.
- **If the edges come out wrong**, tap **Adjust edges** under the page and drag the four corners on the original photo. A close-up shows exactly where each corner is. This also straightens photos where the edges couldn't be found.
- **Unfinished scans are kept on the device** (in the browser's storage) for up to 7 days, so closing the tab, tapping **Finish later** or a failed upload doesn't lose any pages. Tap **Scan** to carry on. The copy is removed once the server has filed the document, or when you discard it or sign out. It isn't encrypted by Letterbox and isn't synced to your other devices.
- **ID card or passport** (ticked by itself when every page is card-shaped) puts pages on A4 at real size with their colours left alone. The front and back of a licence share one sheet. Turn pages the right way up first: a passport's photo page is wide, an opened passport is tall.
- **To reorder pages**, press and hold one and drag it, or use the arrows.
- **Low detail** marks pages under about 130 dots per inch. Where the browser allows it, Letterbox takes a full photo by itself when the live picture isn't detailed enough.
- The thresholds for "sharp enough" were tuned on synthetic photos, so they may need adjusting after real-world use (`quality()` in `static/index.html`).

## Bills

Home lists what there is **to pay**, with a total, apart from **dates** such as appointments and expiries.

- Press **Paid** and today's date is recorded and the bill leaves the list. **Undo** puts it back. Letterbox only keeps track: it never makes payments.
- A bill you have not marked as paid stays on the list as late. Old paperwork doesn't: a bill already more than 30 days overdue when you add it is taken as settled.
- Open a bill and tick **I pay … by Direct Debit** to show all your bills from that sender under "By Direct Debit", with the date the money leaves. They are never late. In a household, each person sets this for their own bills.
- For council tax paid in instalments, the first instalment is shown when the bill gives its amount. Later instalments are not tracked.

## Getting rid of the paper

Each document gets a *shred verdict*. Paper is "ready" only when **all** hold:
1. Scanned and stored (SHA-256 de-duplicated).
2. **You** ticked "I've checked the scan" (every page present and readable).
3. A backup made *after* the document was added exists.
4. The type isn't one where the original matters (wills/LPAs, passports, driving licences & other ID, birth/marriage certificates, title deeds,
   V5C, education certificates are always "keep the original"; unrecognised types need an explicit override).

The **Paper** page lists what is safe to shred, with a tick box for each, and shows each outstanding step once with the papers waiting for it.
If you tick one by mistake, press **Undo**, or open the document later and press *Recorded by mistake*.

The server enforces this (HTTP 409 otherwise) and every shred/delete/backup is written to the Activity log.
Each type shows a suggested minimum retention (e.g. HMRC records ~6 years) – **practical guidance, not legal advice.**

## Cloud copy (for a server with no OneDrive/iCloud client)

This keeps ordinary, readable copies of every document in the cloud. If you only want your backups there, it is much simpler to
connect the account on the Backups page: see "Backups".

Letterbox writes every document to `./mirror` as an ordinary file (`<tax year or year>/<type>/<date> - <title>.pdf`,
renamed when you edit details, never deleted by the app). The optional **rclone** container uploads that folder to
OneDrive (or Google Drive, Dropbox, S3 …) every 5 minutes using `rclone copy`, which never deletes anything in the cloud.
It tells Letterbox when an upload run succeeds, so **"ready to shred" waits for the cloud to really have the file**.
Backups (including the database) go in `mirror/_backups` and are uploaded too.

One-time setup — easiest way: configure rclone on your Mac (it has a browser), then copy one file to the server:
```bash
# On your Mac
brew install rclone
rclone config            # n) New remote  name: onedrive  type: onedrive  -> browser opens, sign in
                         # Recommended: n) New remote  name: letterbox-crypt  type: crypt  remote: onedrive:LetterboxEncrypted
                         #   set two passwords and WRITE THEM DOWN SOMEWHERE SAFE (lose them = lose the cloud copy)
rclone lsd onedrive:     # test: lists your OneDrive folders
rclone config file       # prints the path of rclone.conf (usually ~/.config/rclone/rclone.conf)

# On the server (in the Letterbox folder)
mkdir -p mirror cloud-status rclone
#   copy that rclone.conf to ./rclone/rclone.conf   (e.g. scp ~/.config/rclone/rclone.conf server:/path/to/letterbox/rclone/)
#   edit .env: uncomment COMPOSE_PROFILES, UKDOCS_CLOUD_STATUS_FILE and RCLONE_REMOTE (letterbox-crypt: if you made the crypt remote)
UID=$(id -u) GID=$(id -g) docker compose up -d --build
```
(Server-only alternative with no Mac: run `rclone authorize "onedrive"` on any computer with a browser, then
`docker compose run --rm -it --entrypoint rclone rclone-sync config --config /config/rclone.conf` on the server and paste the token.)

Restoring: `rclone copy letterbox-crypt: ./restore --config rclone/rclone.conf` (or download the plain files from OneDrive if you
didn't encrypt). Notes: if you edit a document's title/date the app renames the local file, and the cloud then keeps both
names (copy never deletes). Without encryption, OneDrive holds readable copies of sensitive paperwork. `rclone/rclone.conf`
holds your login token — keep it private.

Not using Docker? On a Mac/PC with a sync client, just set `UKDOCS_MIRROR_DIR` to a folder inside OneDrive/iCloud Drive
(and `UKDOCS_BACKUP_COPY_DIR` beside it) and leave `UKDOCS_CLOUD_STATUS_FILE` unset.

## Email-in
Forward a bill, or have a supplier email it straight to a dedicated mailbox, and Letterbox files the attachments (PDFs and photos; logos and tiny images are ignored). An email with no attachment is kept as a text document, which suits e-receipts.

1. Make a mailbox only for this (a new Gmail/Outlook address is fine) and create an **app password** for it.
2. Put `UKDOCS_IMAP_HOST`, `UKDOCS_IMAP_USER`, `UKDOCS_IMAP_PASSWORD` in `.env`, plus `UKDOCS_IMAP_ALLOW` listing who may add documents (`me@hotmail.co.uk`, or `@mybank.co.uk` for a whole domain). **Set the allow-list**, otherwise anyone who learns the address can put files in your system.
3. `docker compose up -d`. It checks every 2 minutes (`UKDOCS_IMAP_INTERVAL`), reads only unread mail, marks it read once filed, and never deletes anything. Home shows when it last checked, or the error if the login fails.

## Households and accounts

Open **People & sign-in** and create the first account. It becomes the administrator and owns everything already stored.
Then add the others.

* **Private by default.** A document is visible only to the person who added it, until they press **Share with household**.
  Anyone can edit a shared document; only its owner can delete it or make it private again.
* **Who is it for?** is a label on each document ("Sam", "the car") that you can filter by. It works without accounts too,
  and does not hide anything.
* Files from the `consume` folder and email-in go to the first administrator, privately.
* Rules apply to the whole household, and everyone can see them. Collection names must be unique across the household.
* **Password requirements:** at least 12 characters; not a common word, a name or a keyboard pattern, even with numbers or symbols added; not your own name or username. Capitals and symbols are optional. Three or more unrelated words is a good choice. The check happens on your server. Existing passwords keep working, but anyone whose password is easy to guess is asked on Home to change it.
* **Wrong tries:** 5 from one connection, or 10 for one account from anywhere, then a wait that starts at 30 seconds and doubles up to a day: about 20 tries on the first day, then about one a day. Devices you have signed in on before are not held up by other people's wrong tries. Restarting Letterbox clears the waits.
* Two-step sign-in (an authenticator app), a sign-in history and sign-out are built in.
* Scripts that sent `UKDOCS_PASSWORD` as a header stop working once accounts exist.

**What an administrator can reach.** They cannot open private documents in the app, but they can reset passwords, download
backups (which hold everyone's documents), and usually control the server. Choose someone everyone trusts.

Locked out? On the server: `docker exec <container> letterbox reset-password <username>`.

**On the internet.** With accounts or `UKDOCS_PASSWORD` set, nothing but the sign-in page is served without signing in. Until one of
them is set, Letterbox answers only on your own network. Visitors who arrive through Cloudflare on `http://` are sent to `https://`.
Turn on two-step sign-in for every account, and consider putting Cloudflare Access or Tailscale in front as a second door.

## Encryption

Set `UKDOCS_KEY` to a long random value (`openssl rand -base64 32`) and restart. Documents, thumbnails and backups are encrypted
with AES-256-GCM, including those already stored. **Keep a copy of the key somewhere other than the server**: nobody can recover
documents without it. Letterbox will not start with a missing or different key.

* **Not encrypted:** the database on the server, which holds titles, details and the text read from each document (search needs
  it). Use an encrypted disk to cover that. Backups contain the database and are encrypted whole.
* **Not encrypted:** the cloud folder copy (`UKDOCS_MIRROR_DIR`), which exists to be readable, though backups copied there are.
  Use an rclone `crypt` remote if you want it unreadable in the cloud. The Docker Compose file turns this folder on.
* Backups copied elsewhere before you set the key stay as they were.
* A key kept in the server's settings protects copied files and backups, not a server someone has taken over.
* Open a backup anywhere: `UKDOCS_KEY='…' letterbox decrypt letterbox-backup-….zip.enc backup.zip`

**Post-quantum.** Quantum computers threaten public-key methods, which Letterbox uses only for HTTPS. When it serves HTTPS itself
it prefers the hybrid X25519 + ML-KEM-768 key exchange (FIPS 203), so traffic recorded now stays private. Behind a proxy, the
proxy decides. Certificates themselves still use ordinary signatures, because browsers do not yet accept post-quantum ones.
Stored files (AES-256), passwords (PBKDF2-SHA-256) and sign-in tokens do not depend on public-key methods.

## Backups

A backup is a consistent snapshot of the database plus all documents, written as a zip to `<data>/backups`. It is encrypted if
`UKDOCS_KEY` is set, and a plain zip otherwise. Previews are left out and redrawn after a restore.

**On a schedule.** Letterbox backs up every day at 03:00 UK time. Change that to weekly, another hour or off under
**Home → Backup** (administrators only). One missed while the server was off is made when it comes back, one that fails is
tried again every hour and shown on Home, and nothing is made when nothing has changed. It refuses to start if the disk is too
full. The newest `UKDOCS_BACKUP_KEEP` (7) are kept; each is a full copy, so allow for that much space.

**A backup on the server's own disk is lost with that disk.** Get copies off it in one of these ways:

* **Another drive or a NAS:** mount it into the container and set `UKDOCS_BACKUP_COPY_DIR` to it, for example a volume
  `/mnt/nas/letterbox:/backup` with `UKDOCS_BACKUP_COPY_DIR=/backup`. The container's user (1000) needs to be able to write there.
  Each copy is read back and compared, and the newest `UKDOCS_BACKUP_COPY_KEEP` (30) are kept. If the drive goes missing you are told.
* **OneDrive, Google Drive or Dropbox:** open **Home → Backup** and choose Connect. You sign in on your own computer with one
  `rclone` command and paste what it prints; there is nothing to add to the container. Each new backup is uploaded, checked and
  the newest 7 kept (you can change that). Failed uploads are tried again every hour and shown on Home. Set `UKDOCS_KEY` first so
  that what is uploaded is encrypted. The sign-in is kept in `<data>/rclone.conf`, readable only by Letterbox, and is never
  included in a backup. To withdraw it, disconnect here and remove rclone from the connected apps in that account.
* **A readable copy in the cloud:** with the rclone sidecar (see "Cloud copy"), `docker-compose.yml` already puts copies where they are uploaded. The sidecar never
  deletes anything in the cloud, so old backups build up there: a weekly schedule helps, and clear them out now and then.
* **By hand:** **Back up now** also downloads a copy to the device you are using. Without one of the others, Home reminds you
  when new documents have gone two weeks without a copy elsewhere.

Paper is only "ready to shred" once a backup is known to be elsewhere by one of those routes. Letterbox can't tell whether you keep
the download, or whether two "different" disks are the same machine.

**To restore:** stop Letterbox, decrypt the backup if its name ends in `.enc` (`letterbox decrypt <in> <out>` with the same
`UKDOCS_KEY`), unzip it into an empty data folder owned by user 1000, and start Letterbox on that folder.

## Versions

The foot of the Home page shows the version you are running and whether a newer one has been released. Letterbox looks once a day
at the `VERSION` file in its GitHub repository and sends nothing about you or your documents; `UKDOCS_UPDATE_CHECK=0` turns that
off. It never updates itself: redeploy to update.

## Development

```bash
go vet . && go test ./...        # unit and API tests (no external services needed)
node demo/test_scanlib.js        # the scan-flattening engine in static/index.html
```
* The whole UI is one file, `static/index.html`, embedded into the binary at build time. Rebuild after editing it.
* `demo/` holds the clickable demo page (`letterbox-demo.html`), its mock API (`mock.js`) and the scan-engine test.
* Code layout: `uk.go` (UK rules), `ingest.go` (filing, shred checks, backup, mirror), `api.go` (HTTP API), `db.go`,
  `extract.go` / `photo.go` (text, thumbnails, PDF assembly, photo clean-up), `rules.go`, `mailin.go`,
  `auth.go` (accounts, who sees what), `crypt.go` (file encryption), `tls.go`, `main.go`.

> Naming note: the app is called Letterbox, but settings keep their original `UKDOCS_*` names so existing setups keep working.

## Known limits

* OCR needs Tesseract; without it, scans are stored but unsearchable (flagged "Needs OCR"). Originals are stored
  unmodified, with no searchable-PDF output yet.
* Backups are not scheduled automatically.
* The detection rules in `uk.go` are regex-based and will misfire on odd layouts. Every field is editable, and
  "Re-detect" re-runs them after you improve the rules.
* The "found / check" chips show whether a value was found, not how confident the match was.
* Phone camera thresholds were tuned on synthetic photos and may need adjusting after real-world use.
* If you need legal evidential weight (e.g. business disputes), look at BS 10008 and keep originals longer. Retention
  suggestions are practical guidance, not legal advice.
