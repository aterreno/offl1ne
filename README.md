# offl1ne

Take your digital life offline: pull your Google Drive & Google Takeout archives into a clean, deduplicated local vault, and run a modern open-source "Google Suite" on your laptop, external SSD, or NAS.

## What `offl1ne` Solves

1. **Google Drive without Takeout zip hell (`offl1ne drive`)**
   - Uses `rclone copy` (non-destructive!) so deleting files from Google Drive later to cancel/downgrade subscriptions **never** deletes your local copy.
   - Automatically exports proprietary Google Docs / Sheets / Slides into open offline formats (`docx`, `xlsx`, `pptx`, `svg`, or `odt`, `ods`, `odp`, `pdf`).
   - Built-in `--max-per-type 20` sampling for safe inventory dry-runs or small local test pulls before downloading terabytes.
2. **Google Takeout archive automation (`offl1ne takeout`)**
   - Scans multi-part `.zip` / `.tgz` / `.tar.gz` Takeout sets, sorts parts naturally, and **warns if any archive part is missing** before unpacking.
   - Streams archives one by one with checkpointing (`state/manifest.json`) and optional `--delete-archives` so you don't need 3× free disk space.
   - **SHA-256 deduplication** eliminates duplicate photos Google Takeout exports across albums.
   - **Two-pass Google Photos JSON metadata repair** handles split archives (photo in `-001.zip`, JSON in `-002.zip`), `.supplemental-metadata.json`, truncated suffixes, `photo(1).jpg` ↔ `photo.jpg(1).json`, `-edited` variants, and Live Photo `.mov`/`.mp4` companions—fixing file dates (`mtime`), organizing into `YYYY/MM/`, and optionally embedding EXIF/GPS via `exiftool`.
   - Routes and indexes **Gmail** (`.mbox`), **Contacts** (`.vcf`), **Calendar** (`.ics`), and **Drive** cleanly into plain-file folders with zero vendor lock-in.
3. **Turnkey Local & NAS "Google Suite" (`offl1ne stack`)**
   - Generates a portable Docker Compose stack with:
     - **[Immich](https://immich.app/)** — Modern Google Photos visualizer, video player, AI search & mobile backup (mounts your `data/photos` directly as a read-only External Library with zero duplicate storage).
     - **[Nextcloud](https://nextcloud.com/) + [Collabora Online](https://www.collaboraonline.com/)** — Google Drive, in-browser Docs/Sheets/Slides, Calendar (CalDAV), and Contacts (CardDAV).
     - **Local Portal (`http://localhost:8000`)** — One clean dashboard linking your entire offline suite.

---

## 3-Command Quick Start (Zero Config)

```bash
# 1. Install
brew install aterreno/tap/offl1ne rclone

# 2. Start Docker + launch & auto-configure your local Photos, Drive, Docs, Calendar & Contacts
offl1ne start

# 3. Connect Google Drive, pull your files, and unpack any Google Takeout zips
offl1ne sync
```

Then open **http://localhost:8000**! Everything lives inside `~/offl1ne-vault` by default (zero flags required) and can be moved verbatim to a NAS later. Stop everything anytime with `offl1ne stop`.

---

## Install

### Homebrew (macOS & Linux)

```bash
brew tap aterreno/tap
brew install offl1ne
```

Recommended companion tools:

```bash
brew install rclone exiftool
```

### Go Install

```bash
go install github.com/aterreno/offl1ne/cmd/offl1ne@latest
```

### Build From Source (Zero External Dependencies)

```bash
make build
./bin/offl1ne version

# Cross-compile static binaries for macOS + x86_64/ARM64 NAS devices:
make build-all
```

---

## Quick Start

### 1. Initialize a Portable Vault

Put your vault on your Mac or directly on an external SSD so you can move it to a NAS later verbatim:

```bash
offl1ne init --vault ~/offl1ne-vault
export OFFL1NE_VAULT=~/offl1ne-vault
offl1ne doctor
```

### 2. Preview & Pull Google Drive (No Takeout Needed)

```bash
# Authorize read-only Google Drive access via rclone
offl1ne drive setup

# Safe dry-run inventory capped at 20 files per file type:
offl1ne drive pull --dry-run --max-per-type 20

# Pull your full Drive (Docs/Sheets/Slides exported to open formats):
offl1ne drive pull --export-formats docx,xlsx,pptx,pdf

# Optional: also pull "Shared with me"
offl1ne drive pull --shared-with-me
```

### 3. Pull Google Photos, Gmail, Contacts & Calendar (Google Takeout)

#### Recommended Method: "Add to Drive" (Zero Browser Downloads, 100% Resumable!)

Browser downloads of multi-part Takeout zips often fail mid-transfer on flaky Wi-Fi and require re-authenticating per file. Instead, let Google deliver your Takeout straight to your own Google Drive and let `offl1ne` pull it resumably:

1. Go to [takeout.google.com](https://takeout.google.com/).
2. Click **Deselect all**, then select **Google Photos**, **Mail**, **Contacts**, and **Calendar** *(uncheck Drive — `offl1ne drive pull` already mirrors Drive directly without zip splitting)*.
3. Click **Next step** and choose:
   - **Delivery method:** **`Add to Drive`** *(best option — avoids flaky browser downloads completely!)*
   - **File type & size:** `.zip` and **`10 GB`** or **`50 GB`** chunks.
4. Click **Create export** and wait for Google's email saying your export is ready in your Drive's `Takeout/` folder.
5. Run one command to resumably pull every part, verify completeness, unpack, deduplicate, repair photo timestamps/EXIF into `YYYY/MM/`, and reclaim zip disk space:

```bash
offl1ne takeout pull --delete-archives
```

*(Note: `offl1ne drive pull` automatically skips `/Takeout/**` so giant raw Takeout zips never clutter your clean `data/drive` folder.)*

#### Alternative Method: Manual Browser Download

If you don't have enough free Google Drive space for "Add to Drive", choose **Send download link via email**, download the `.zip` / `.tgz` files into `~/offl1ne-vault/staging/takeout/` (or `~/Downloads/takeout`), then run:

```bash
# 1. Verify all parts are present and valid
offl1ne takeout scan ~/Downloads/takeout

# 2. Stream-unpack, deduplicate, repair photo dates/EXIF, and reclaim archive disk space as you go
offl1ne takeout unpack ~/Downloads/takeout --delete-archives
```

### 4. Launch Your Local Google Suite

```bash
offl1ne stack init --profile full    # or --profile photos | --profile drive
offl1ne stack up
```

Open **http://localhost:8000** for your local portal:
- **Photos & Videos (Immich):** `http://localhost:2283`
- **Drive, Docs, Calendar & Contacts (Nextcloud):** `http://localhost:8080`
- Auto-generated credentials live in `<vault>/stack/.env`.

### 5. Check Vault Status Anytime

```bash
offl1ne status
```

---

## Moving to a NAS Later

See [docs/NAS_MIGRATION.md](docs/NAS_MIGRATION.md) for step-by-step instructions on moving your vault from your Mac/external drive to a NAS, plus guidance on NAS OS/firmware options (Docker on vendor NAS vs. TrueNAS SCALE / OpenMediaVault / Debian).

## License

MIT — see [LICENSE](LICENSE).
