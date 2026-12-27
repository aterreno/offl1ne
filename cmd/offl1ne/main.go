package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aterreno/offl1ne/internal/config"
	"github.com/aterreno/offl1ne/internal/doctor"
	"github.com/aterreno/offl1ne/internal/drive"
	"github.com/aterreno/offl1ne/internal/importer"
	"github.com/aterreno/offl1ne/internal/mailviewer"
	"github.com/aterreno/offl1ne/internal/manifest"
	"github.com/aterreno/offl1ne/internal/stack"
	"github.com/aterreno/offl1ne/internal/takeout"
)

var version = "0.4.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "help", "-h", "--help":
		printUsage()
	case "version", "-v", "--version":
		fmt.Printf("offl1ne v%s\n", version)
	case "start":
		err = cmdStart(args)
	case "stop":
		err = cmdStop(args)
	case "sync":
		err = cmdSync(args)
	case "init":
		err = cmdInit(args)
	case "doctor":
		err = cmdDoctor(args)
	case "drive":
		err = cmdDrive(args)
	case "takeout":
		err = cmdTakeout(args)
	case "stack":
		err = cmdStack(args)
	case "import":
		err = cmdImport(args)
	case "mail":
		err = cmdMail(args)
	case "status":
		err = cmdStatus(args)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command %q\n\n", cmd)
		printUsage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Printf(`offl1ne v%s — Your personal Google Suite, offline (Mac, external SSD, or NAS)

SIMPLE COMMANDS (start here — zero config required):
  start      Start Docker + launch & auto-configure your local Photos, Drive, Docs, Calendar & Contacts
  sync       Connect Google Drive (if needed), pull your files, and unpack any Takeout zips
  status     See everything in your offline vault and where it lives
  stop       Shut down your local apps cleanly

ADVANCED COMMANDS:
  init       Initialize a vault in a custom location (default: ~/offl1ne-vault)
  doctor     Check Docker, rclone, exiftool, and free disk space
  drive      Fine-grained Google Drive commands (setup, pull --dry-run --max-per-type 20, status)
  takeout    Scan & unpack multi-part Google Takeout .zip/.tgz archives with EXIF repair & dedupe
  stack      Manage Docker Compose directly (init, up, down, status, logs, setup-apps)
  import     Bulk upload photos into Immich via API / immich-go

QUICK START:
  offl1ne start
  offl1ne sync
  offl1ne stop

Default vault: ~/offl1ne-vault (override with --vault <path> or OFFL1NE_VAULT).
`, version)
}

func cmdStart(args []string) error {
	fs := flag.NewFlagSet("start", flag.ExitOnError)
	vaultFlag := fs.String("vault", "", "Vault directory path (default: ~/offl1ne-vault)")
	profile := fs.String("profile", "", "Stack profile: full (default), photos, or drive")
	skipProvision := fs.Bool("skip-setup", false, "Skip automatic Immich & Nextcloud Drive/Office/Contacts/Calendar wiring")
	_ = fs.Parse(args)

	vaultPath, err := config.ResolveVaultPath(*vaultFlag)
	if err != nil {
		return err
	}
	cfg, err := config.InitVault(vaultPath, false)
	if err != nil {
		return err
	}

	if err := stack.EnsureDockerRunning(os.Stdout); err != nil {
		return err
	}

	prof := *profile
	if prof == "" {
		prof = cfg.Stack.Profile
	}
	composeFile := filepath.Join(cfg.StackDir(), "docker-compose.yml")
	if _, err := os.Stat(composeFile); os.IsNotExist(err) || *profile != "" {
		if err := stack.Generate(cfg, prof, false); err != nil {
			return err
		}
	}

	fmt.Println("Starting your local Google Suite (Photos, Drive, Office, Calendar & Contacts)...")
	fmt.Println("(First-time boot pulls container images; future starts take ~2 seconds.)")
	if err := stack.RunCompose(cfg, "up", "-d"); err != nil {
		return err
	}

	if !*skipProvision {
		if cfg.Stack.Profile == "full" || cfg.Stack.Profile == "photos" {
			if err := stack.ProvisionImmich(cfg, os.Stdout); err != nil {
				fmt.Printf("Note (Immich): %v\n", err)
			}
		}
		if cfg.Stack.Profile == "full" || cfg.Stack.Profile == "drive" {
			if err := stack.ProvisionNextcloud(cfg, os.Stdout); err != nil {
				fmt.Printf("Note (Nextcloud): %v\n", err)
			}
		}
	}

	creds := stack.ReadCredentials(cfg)
	fmt.Println("\n============================================================")
	fmt.Println("  Your offline Google Suite is LIVE!")
	fmt.Println("============================================================")
	fmt.Printf("  Home Portal:  http://localhost:%d\n", cfg.Stack.PortalPort)
	if cfg.Stack.Profile == "full" || cfg.Stack.Profile == "photos" {
		fmt.Printf("  Photos:       http://localhost:%d  (Immich)\n", cfg.Stack.ImmichPort)
		fmt.Printf("    Login:      %s / %s\n", creds.ImmichEmail, creds.ImmichPassword)
	}
	if cfg.Stack.Profile == "full" || cfg.Stack.Profile == "drive" {
		fmt.Printf("  Drive & Docs: http://localhost:%d  (Nextcloud)\n", cfg.Stack.NextcloudPort)
		fmt.Printf("    Login:      %s / %s\n", creds.NextcloudUser, creds.NextcloudPassword)
	}
	fmt.Printf("  Vault folder: %s\n", cfg.VaultRoot)
	fmt.Println("============================================================")
	return nil
}

func cmdStop(args []string) error {
	fs := flag.NewFlagSet("stop", flag.ExitOnError)
	vaultFlag := fs.String("vault", "", "Vault directory path (default: ~/offl1ne-vault)")
	_ = fs.Parse(args)

	cfg, err := loadVault(*vaultFlag)
	if err != nil {
		return err
	}
	return stack.RunCompose(cfg, "down")
}

func cmdSync(args []string) error {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	vaultFlag := fs.String("vault", "", "Vault directory path (default: ~/offl1ne-vault)")
	dryRun := fs.Bool("dry-run", false, "Preview what would be pulled without writing files")
	maxPerType := fs.Int("max-per-type", 0, "Cap Google Drive pull at N files per file type")
	takeoutDir := fs.String("takeout-dir", "", "Optional folder containing Google Takeout .zip/.tgz files")
	deleteArchives := fs.Bool("delete-archives", false, "Delete each Takeout zip after verified extraction")
	_ = fs.Parse(args)

	vaultPath, err := config.ResolveVaultPath(*vaultFlag)
	if err != nil {
		return err
	}
	cfg, err := config.InitVault(vaultPath, false)
	if err != nil {
		return err
	}

	// Step 1: Ensure Google Drive remote exists, or run interactive setup
	remotes, err := drive.ListRemotes()
	if err != nil {
		return err
	}
	hasRemote := false
	for _, r := range remotes {
		if r == cfg.Drive.RemoteName {
			hasRemote = true
			break
		}
	}
	if !hasRemote {
		fmt.Println("Step 1/2: Connect your Google Drive (one-time read-only login)...")
		if err := drive.Setup(cfg, cfg.Drive.RemoteName); err != nil {
			return err
		}
	}

	fmt.Println("Step 1/2: Syncing Google Drive...")
	if err := drive.Pull(cfg, drive.PullOptions{
		MaxPerType: *maxPerType,
		DryRun:     *dryRun,
		Out:        os.Stdout,
	}); err != nil {
		return err
	}

	// Step 2: Automatically unpack any Takeout archives if present
	src := *takeoutDir
	if src == "" {
		src = cfg.StagingTakeoutDir()
	}
	if scan, err := takeout.ScanDir(src, false); err == nil && len(scan.AllFiles) > 0 {
		fmt.Printf("\nStep 2/2: Found %d Google Takeout archive(s) in %s — unpacking...\n", len(scan.AllFiles), src)
		_, err := takeout.Unpack(cfg, takeout.UnpackOptions{
			SourceDir:      src,
			OrganizeByDate: true,
			WriteEXIF:      true,
			DeleteArchives: *deleteArchives,
			DryRun:         *dryRun,
			Out:            os.Stdout,
		})
		if err != nil {
			return err
		}
	} else {
		fmt.Printf("\nStep 2/2: No Takeout archives in %s (drop Google Photos/Gmail/Contacts Takeout zips there anytime and re-run 'offl1ne sync').\n", src)
	}
	return nil
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	vaultFlag := fs.String("vault", "", "Vault directory path (default: $OFFL1NE_VAULT or ./vault)")
	force := fs.Bool("force", false, "Overwrite offl1ne.json if it already exists")
	_ = fs.Parse(args)

	vaultPath, err := config.ResolveVaultPath(*vaultFlag)
	if err != nil {
		return err
	}
	cfg, err := config.InitVault(vaultPath, *force)
	if err != nil {
		return err
	}

	fmt.Printf("Initialized offl1ne vault at: %s\n\n", cfg.VaultRoot)
	fmt.Println("Portable layout created:")
	fmt.Printf("  %-22s  Drop Google Takeout .zip/.tgz archives here\n", "staging/takeout/")
	fmt.Printf("  %-22s  Mirrored Google Drive (Docs/Sheets/Slides -> open formats)\n", "data/drive/")
	fmt.Printf("  %-22s  Cleaned, EXIF-dated, deduplicated Photos & Videos\n", "data/photos/")
	fmt.Printf("  %-22s  Extracted Gmail (.mbox), Contacts (.vcf), Calendar (.ics)\n", "data/{mail,contacts,calendar}/")
	fmt.Printf("  %-22s  Docker Compose Google Suite (Immich + Nextcloud + Collabora)\n", "stack/")
	fmt.Println("\nNext steps:")
	fmt.Printf("  1. export OFFL1NE_VAULT=%q\n", cfg.VaultRoot)
	fmt.Println("  2. offl1ne doctor")
	fmt.Println("  3. offl1ne drive setup && offl1ne drive pull")
	fmt.Println("  4. offl1ne takeout unpack <path-to-takeout-zips>")
	fmt.Println("  5. offl1ne stack init && offl1ne stack up")
	return nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	vaultFlag := fs.String("vault", "", "Vault directory path for disk space check")
	_ = fs.Parse(args)

	vaultPath, _ := config.ResolveVaultPath(*vaultFlag)
	if _, err := os.Stat(vaultPath); err != nil {
		vaultPath = "."
	}

	rep := doctor.Run(vaultPath)
	fmt.Printf("offl1ne doctor (%s/%s)\n\n", rep.OS, rep.Arch)

	for _, t := range rep.Tools {
		status := "MISSING"
		detail := "install: " + t.InstallHint
		if t.Installed {
			status = "OK     "
			detail = t.Version
		}
		fmt.Printf("  [%s] %-10s  %s\n", status, t.Name, t.RequiredFor)
		fmt.Printf("                       %s\n", detail)
	}

	fmt.Println()
	if rep.DockerRunning {
		fmt.Println("  [OK     ] docker daemon is running")
	} else {
		fmt.Println("  [WARN   ] docker daemon is not running (start Docker Desktop / OrbStack before 'offl1ne stack up')")
	}

	if rep.Disk != nil {
		fmt.Printf("  [DISK   ] %s -> %s free of %s total\n",
			rep.Disk.Path,
			doctor.FormatBytes(rep.Disk.FreeBytes),
			doctor.FormatBytes(rep.Disk.TotalBytes),
		)
	}
	return nil
}

func cmdDrive(args []string) error {
	if len(args) == 0 {
		fmt.Println("Usage: offl1ne drive <setup|pull|status> [flags]")
		return nil
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "setup":
		fs := flag.NewFlagSet("drive setup", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		remote := fs.String("remote", "", "rclone remote name (default: gdrive)")
		_ = fs.Parse(subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		return drive.Setup(cfg, *remote)

	case "pull":
		fs := flag.NewFlagSet("drive pull", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		remote := fs.String("remote", "", "rclone remote name (default from offl1ne.json)")
		subpath := fs.String("path", "", "Optional subfolder in Google Drive to pull")
		formats := fs.String("export-formats", "", "Export formats for Google Docs/Sheets/Slides (default: docx,xlsx,pptx,svg)")
		transfers := fs.Int("transfers", 0, "Parallel file transfers")
		checkers := fs.Int("checkers", 0, "Parallel checkers")
		maxPerType := fs.Int("max-per-type", 0, "Stop at N files per file type (great for dry-runs or small sample pulls)")
		shared := fs.Bool("shared-with-me", false, "Pull files from 'Shared with me' instead of 'My Drive'")
		includeTakeout := fs.Bool("include-takeout", false, "Include /Takeout/** folder in data/drive (default: false; use 'offl1ne takeout pull' instead)")
		ackAbuse := fs.Bool("ack-abuse", false, "Download files Google flags as potentially abusive")
		dryRun := fs.Bool("dry-run", false, "Preview what would be downloaded without writing files")
		_ = fs.Parse(subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		return drive.Pull(cfg, drive.PullOptions{
			RemoteName:     *remote,
			RemoteSubpath:  *subpath,
			ExportFormats:  *formats,
			Transfers:      *transfers,
			Checkers:       *checkers,
			MaxPerType:     *maxPerType,
			SharedWithMe:   *shared,
			IncludeTakeout: *includeTakeout,
			AckAbuse:       *ackAbuse,
			DryRun:         *dryRun,
			Out:            os.Stdout,
		})

	case "status":
		fs := flag.NewFlagSet("drive status", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = fs.Parse(subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		files, bytes, err := drive.LocalStats(cfg.DriveDir())
		if err != nil {
			return err
		}
		fmt.Printf("Local Drive mirror: %s\n", cfg.DriveDir())
		fmt.Printf("  Files: %d (%s)\n", files, doctor.FormatBytes(uint64(bytes)))
		fmt.Printf("  Configured remote: %s (export formats: %s)\n", cfg.Drive.RemoteName, cfg.Drive.ExportFormats)
		if about, err := drive.RemoteAbout(cfg.Drive.RemoteName); err == nil && about != "" {
			fmt.Println("\nGoogle Drive remote quota:")
			for _, line := range strings.Split(about, "\n") {
				fmt.Printf("  %s\n", line)
			}
		}
		return nil

	default:
		return fmt.Errorf("unknown drive subcommand %q (use: setup, pull, status)", sub)
	}
}

func cmdTakeout(args []string) error {
	if len(args) == 0 {
		fmt.Println("Usage: offl1ne takeout <pull|scan|unpack> [flags]")
		fmt.Println("  pull    (Recommended) Pull Takeout zips from Google Drive ('Add to Drive') resumably & unpack")
		fmt.Println("  scan    Verify multi-part Takeout .zip/.tgz sets & detect missing parts")
		fmt.Println("  unpack  Stream-unpack, deduplicate, and repair photo timestamps/EXIF")
		return nil
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "pull":
		fs := flag.NewFlagSet("takeout pull", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		remote := fs.String("remote", "", "rclone remote name (default from offl1ne.json)")
		remotePath := fs.String("path", "Takeout", "Google Drive folder where Takeout placed its zips (default: Takeout)")
		unpackAfter := fs.Bool("unpack", true, "Automatically unpack, deduplicate, and repair photos right after download")
		deleteArchives := fs.Bool("delete-archives", false, "Delete each local Takeout zip after verified extraction to save disk space")
		organize := fs.Bool("organize-by-date", true, "Organize unpacked photos into YYYY/MM/ folders by capture date")
		writeEXIF := fs.Bool("write-exif", true, "Embed Takeout JSON date/GPS into EXIF when exiftool is installed")
		dryRun := fs.Bool("dry-run", false, "Preview what would be pulled/unpacked without writing files")
		_ = fs.Parse(subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		if err := drive.PullTakeout(cfg, drive.PullOptions{
			RemoteName:    *remote,
			RemoteSubpath: *remotePath,
			DryRun:        *dryRun,
			Out:           os.Stdout,
		}); err != nil {
			return err
		}
		if !*unpackAfter || *dryRun {
			return nil
		}
		fmt.Println("\nUnpacking downloaded Takeout archives...")
		rep, err := takeout.Unpack(cfg, takeout.UnpackOptions{
			SourceDir:      cfg.StagingTakeoutDir(),
			OrganizeByDate: *organize,
			WriteEXIF:      *writeEXIF,
			DeleteArchives: *deleteArchives,
			Out:            os.Stdout,
		})
		if err != nil {
			return err
		}
		printUnpackSummary(rep)
		return nil

	case "scan":
		fs := flag.NewFlagSet("takeout scan", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		validate := fs.Bool("validate", true, "Validate archive headers")
		_ = parseFlagsFlexible(fs, subArgs)

		srcDir := fs.Arg(0)
		if srcDir == "" {
			cfg, err := loadVault(*vaultFlag)
			if err != nil {
				return err
			}
			srcDir = cfg.StagingTakeoutDir()
		}

		res, err := takeout.ScanDir(srcDir, *validate)
		if err != nil {
			return err
		}
		fmt.Printf("Takeout Scan: %s\n", res.Dir)
		fmt.Printf("Found %d archive(s) across %d set(s), total %s\n\n",
			len(res.AllFiles), len(res.Groups), doctor.FormatBytes(uint64(res.TotalBytes)))
		for _, g := range res.Groups {
			fmt.Printf("Set: %s (%d part(s), %s)\n", g.GroupKey, len(g.Archives), doctor.FormatBytes(uint64(g.TotalBytes)))
			for _, a := range g.Archives {
				state := "OK"
				if !a.Valid {
					state = "INVALID: " + a.Err
				}
				fmt.Printf("  - %-45s %10s  [%s]\n", a.Name, doctor.FormatBytes(uint64(a.SizeBytes)), state)
			}
			if len(g.MissingParts) > 0 {
				fmt.Printf("  ! WARNING: missing part numbers: %v\n", g.MissingParts)
			}
		}
		if len(res.Warnings) > 0 {
			fmt.Println("\nWarnings:")
			for _, w := range res.Warnings {
				fmt.Printf("  ! %s\n", w)
			}
		}
		return nil

	case "unpack":
		fs := flag.NewFlagSet("takeout unpack", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		srcFlag := fs.String("src", "", "Directory containing Takeout .zip/.tgz archives (default: <vault>/staging/takeout)")
		organize := fs.Bool("organize-by-date", true, "Organize unpacked photos into YYYY/MM/ folders by capture date")
		writeEXIF := fs.Bool("write-exif", true, "Embed Takeout JSON date/GPS into EXIF when exiftool is installed")
		keepSidecars := fs.Bool("keep-sidecars", false, "Keep raw Google Photos .json sidecar files in state/sidecars")
		deleteArchives := fs.Bool("delete-archives", false, "Delete each Takeout archive immediately after verified extraction to save disk space")
		force := fs.Bool("force", false, "Reprocess archives even if recorded in manifest.json")
		dryRun := fs.Bool("dry-run", false, "Preview what would be unpacked without writing or deleting files")
		_ = parseFlagsFlexible(fs, subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		srcDir := *srcFlag
		if srcDir == "" && fs.NArg() > 0 {
			srcDir = fs.Arg(0)
		}
		if srcDir == "" {
			srcDir = cfg.StagingTakeoutDir()
		}

		rep, err := takeout.Unpack(cfg, takeout.UnpackOptions{
			SourceDir:      srcDir,
			OrganizeByDate: *organize,
			WriteEXIF:      *writeEXIF,
			KeepSidecars:   *keepSidecars,
			DeleteArchives: *deleteArchives,
			ForceReprocess: *force,
			DryRun:         *dryRun,
			Out:            os.Stdout,
		})
		if err != nil {
			return err
		}

		printUnpackSummary(rep)
		return nil

	case "repair":
		fs := flag.NewFlagSet("takeout repair", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		organize := fs.Bool("organize-by-date", true, "Organize unpacked photos into YYYY/MM/ folders by capture date")
		writeEXIF := fs.Bool("write-exif", true, "Embed Takeout JSON date/GPS into EXIF via fast exiftool -stay_open workers")
		keepSidecars := fs.Bool("keep-sidecars", false, "Keep raw Google Photos .json sidecar files in state/sidecars")
		workers := fs.Int("workers", 0, "Parallel exiftool workers (default: auto up to 6)")
		_ = parseFlagsFlexible(fs, subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		res, err := takeout.RepairStagedPhotos(cfg, takeout.RepairOptions{
			OrganizeByDate: *organize,
			WriteEXIF:      *writeEXIF,
			KeepSidecars:   *keepSidecars,
			Workers:        *workers,
			Out:            os.Stdout,
		})
		if err != nil {
			return err
		}
		fmt.Printf("\nRepair complete: media=%d, organized=%d, date-repaired=%d, exif-written=%d, warnings=%d\n",
			res.TotalMedia, res.Organized, res.PhotosRepaired, res.EXIFWritten, res.Warnings)
		return nil

	default:
		return fmt.Errorf("unknown takeout subcommand %q (use: pull, scan, unpack, repair)", sub)
	}
}

func printUnpackSummary(rep *takeout.UnpackReport) {
	fmt.Println("\n--- Takeout Unpack Summary ---")
	fmt.Printf("  Archives processed:  %d (skipped: %d, deleted: %d)\n",
		rep.ArchivesProcessed, rep.ArchivesSkipped, rep.ArchivesDeleted)
	fmt.Printf("  Files extracted:     %d\n", rep.FilesExtracted)
	fmt.Printf("  Duplicates skipped:  %d (%s saved)\n",
		rep.DuplicatesSkipped, doctor.FormatBytes(uint64(rep.DuplicateBytes)))
	fmt.Printf("  Photos date-repaired:%d\n", rep.PhotosRepaired)
	if rep.Suite.MailMessages > 0 || rep.Suite.ContactsCount > 0 || rep.Suite.CalendarEvents > 0 {
		fmt.Printf("  Suite data found:    %d emails, %d contacts, %d calendar events\n",
			rep.Suite.MailMessages, rep.Suite.ContactsCount, rep.Suite.CalendarEvents)
	}
	if len(rep.Warnings) > 0 {
		fmt.Println("\nWarnings:")
		for _, w := range rep.Warnings {
			fmt.Printf("  ! %s\n", w)
		}
	}
}

func cmdStack(args []string) error {
	if len(args) == 0 {
		fmt.Println("Usage: offl1ne stack <init|up|down|status|logs> [flags]")
		return nil
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "init":
		fs := flag.NewFlagSet("stack init", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		profile := fs.String("profile", "full", "Stack profile: full (Immich + Nextcloud + Collabora), photos, or drive")
		forceEnv := fs.Bool("force-env", false, "Regenerate stack/.env with new random passwords")
		_ = fs.Parse(subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		if err := stack.Generate(cfg, *profile, *forceEnv); err != nil {
			return err
		}
		fmt.Printf("Generated local/NAS Google Suite stack (%s) in: %s\n", *profile, cfg.StackDir())
		fmt.Printf("  Portal:    http://localhost:%d\n", cfg.Stack.PortalPort)
		if *profile == "full" || *profile == "photos" {
			fmt.Printf("  Immich:    http://localhost:%d  (Photos & Videos)\n", cfg.Stack.ImmichPort)
		}
		if *profile == "full" || *profile == "drive" {
			fmt.Printf("  Nextcloud: http://localhost:%d  (Drive, Docs, Calendar, Contacts)\n", cfg.Stack.NextcloudPort)
		}
		fmt.Printf("  Secrets:   %s\n", filepath.Join(cfg.StackDir(), ".env"))
		fmt.Println("\nStart the stack with: offl1ne stack up")
		return nil

	case "up":
		fs := flag.NewFlagSet("stack up", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = fs.Parse(subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		if err := stack.RunCompose(cfg, "up", "-d"); err != nil {
			return err
		}
		fmt.Printf("\nYour local suite is starting! Open http://localhost:%d\n", cfg.Stack.PortalPort)
		return nil

	case "down":
		fs := flag.NewFlagSet("stack down", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = fs.Parse(subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		return stack.RunCompose(cfg, "down")

	case "status":
		fs := flag.NewFlagSet("stack status", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = fs.Parse(subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		out, err := stack.StatusOutput(cfg)
		fmt.Println(out)
		return err

	case "logs":
		fs := flag.NewFlagSet("stack logs", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = fs.Parse(subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		composeArgs := append([]string{"logs", "--tail=100"}, fs.Args()...)
		return stack.RunCompose(cfg, composeArgs...)

	case "setup-apps":
		fs := flag.NewFlagSet("stack setup-apps", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = fs.Parse(subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		if err := stack.ProvisionImmich(cfg, os.Stdout); err != nil {
			fmt.Printf("Note (Immich): %v\n", err)
		}
		return stack.ProvisionNextcloud(cfg, os.Stdout)

	default:
		return fmt.Errorf("unknown stack subcommand %q (use: init, up, down, status, logs, setup-apps)", sub)
	}
}

func cmdImport(args []string) error {
	if len(args) == 0 {
		fmt.Println("Usage: offl1ne import <all|contacts|calendar|photos> [flags]")
		return nil
	}
	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "all":
		fs := flag.NewFlagSet("import all", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		_ = parseFlagsFlexible(fs, subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		if csum, err := importer.ImportContacts(cfg, "", importer.NextcloudImportOptions{Out: os.Stdout}); err != nil {
			fmt.Printf("Contacts import note: %v\n", err)
		} else {
			fmt.Printf("Contacts imported: %d (failed: %d)\n\n", csum.Imported, csum.Failed)
		}
		if esum, err := importer.ImportCalendars(cfg, "", importer.NextcloudImportOptions{Out: os.Stdout}); err != nil {
			fmt.Printf("Calendar import note: %v\n", err)
		} else {
			fmt.Printf("Calendar event series imported: %d across %v (failed: %d)\n\n", esum.Imported, esum.Targets, esum.Failed)
		}
		if _, err := mailviewer.BuildOrLoadIndex(cfg, false, os.Stdout); err != nil {
			fmt.Printf("Mail index note: %v\n", err)
		}
		return nil

	case "contacts":
		fs := flag.NewFlagSet("import contacts", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		srcDir := fs.String("src", "", "Source contacts directory (default: <vault>/data/contacts)")
		_ = parseFlagsFlexible(fs, subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		sum, err := importer.ImportContacts(cfg, *srcDir, importer.NextcloudImportOptions{Out: os.Stdout})
		if err != nil {
			return err
		}
		fmt.Printf("\nContacts import complete: imported=%d, failed=%d\n", sum.Imported, sum.Failed)
		return nil

	case "calendar":
		fs := flag.NewFlagSet("import calendar", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		srcDir := fs.String("src", "", "Source calendar directory (default: <vault>/data/calendar)")
		_ = parseFlagsFlexible(fs, subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		sum, err := importer.ImportCalendars(cfg, *srcDir, importer.NextcloudImportOptions{Out: os.Stdout})
		if err != nil {
			return err
		}
		fmt.Printf("\nCalendar import complete: imported=%d across %v, failed=%d\n", sum.Imported, sum.Targets, sum.Failed)
		return nil

	case "photos":
		fs := flag.NewFlagSet("import photos", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		srcDir := fs.String("src", "", "Source media directory (default: <vault>/data/photos)")
		url := fs.String("url", "", "Immich URL (default: http://localhost:<immich_port>)")
		apiKey := fs.String("api-key", os.Getenv("IMMICH_API_KEY"), "Immich API key (or set IMMICH_API_KEY)")
		useImmichGo := fs.Bool("use-immich-go", true, "Use immich-go if installed; otherwise use built-in Go uploader")
		dryRun := fs.Bool("dry-run", false, "Preview upload without sending files")
		_ = parseFlagsFlexible(fs, subArgs)

		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		sum, err := importer.ImportPhotos(cfg, importer.PhotosImportOptions{
			SourceDir:   *srcDir,
			ImmichURL:   *url,
			APIKey:      *apiKey,
			UseImmichGo: *useImmichGo,
			DryRun:      *dryRun,
			Out:         os.Stdout,
		})
		if err != nil {
			return err
		}
		fmt.Printf("\nImport complete: uploaded=%d, duplicates=%d, failed=%d\n",
			sum.Uploaded, sum.Duplicates, sum.Failed)
		return nil

	default:
		return fmt.Errorf("unknown import subcommand %q (use: all, contacts, calendar, photos)", sub)
	}
}

func cmdMail(args []string) error {
	sub := "serve"
	subArgs := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		subArgs = args[1:]
	}
	switch sub {
	case "serve":
		fs := flag.NewFlagSet("mail serve", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		addr := fs.String("addr", "127.0.0.1:8095", "Listen address for local Gmail archive web viewer")
		rebuild := fs.Bool("rebuild", false, "Force rebuild of mail-index.json from .mbox files")
		_ = parseFlagsFlexible(fs, subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		return mailviewer.Serve(cfg, *addr, *rebuild, os.Stdout)
	case "index":
		fs := flag.NewFlagSet("mail index", flag.ExitOnError)
		vaultFlag := fs.String("vault", "", "Vault directory path")
		rebuild := fs.Bool("rebuild", true, "Rebuild mail-index.json from .mbox files")
		_ = parseFlagsFlexible(fs, subArgs)
		cfg, err := loadVault(*vaultFlag)
		if err != nil {
			return err
		}
		_, err = mailviewer.BuildOrLoadIndex(cfg, *rebuild, os.Stdout)
		return err
	default:
		return fmt.Errorf("unknown mail subcommand %q (use: serve, index)", sub)
	}
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	vaultFlag := fs.String("vault", "", "Vault directory path")
	_ = fs.Parse(args)

	cfg, err := loadVault(*vaultFlag)
	if err != nil {
		return err
	}
	m, err := manifest.Load(cfg.ManifestPath())
	if err != nil {
		return err
	}

	fmt.Printf("offl1ne Vault Status: %s\n", cfg.VaultRoot)
	fmt.Println(strings.Repeat("=", 60))

	categories := []struct {
		Label string
		Dir   string
	}{
		{"Drive", cfg.DriveDir()},
		{"Photos", cfg.PhotosDir()},
		{"Mail", cfg.MailDir()},
		{"Contacts", cfg.ContactsDir()},
		{"Calendar", cfg.CalendarDir()},
		{"Other", cfg.OtherDir()},
	}

	var grandFiles int
	var grandBytes int64
	for _, c := range categories {
		files, size, _ := drive.LocalStats(c.Dir)
		grandFiles += files
		grandBytes += size
		fmt.Printf("  %-10s %8d files  %12s  (%s)\n", c.Label, files, doctor.FormatBytes(uint64(size)), c.Dir)
	}
	fmt.Println(strings.Repeat("-", 60))
	fmt.Printf("  %-10s %8d files  %12s\n\n", "TOTAL", grandFiles, doctor.FormatBytes(uint64(grandBytes)))

	fmt.Printf("Takeout archives processed: %d\n", len(m.ProcessedArchives))
	fmt.Printf("Duplicates eliminated:      %d (%s saved)\n",
		m.DuplicatesSkipped, doctor.FormatBytes(uint64(m.DuplicateBytes)))
	if m.LastDriveSync != nil {
		fmt.Printf("Last Google Drive pull:     %s\n", m.LastDriveSync.Format("2006-01-02 15:04:05 UTC"))
	}
	if m.Suite.MailMessages > 0 || m.Suite.ContactsCount > 0 || m.Suite.CalendarEvents > 0 {
		fmt.Printf("Suite records indexed:      %d emails, %d contacts, %d calendar events\n",
			m.Suite.MailMessages, m.Suite.ContactsCount, m.Suite.CalendarEvents)
	}
	fmt.Printf("Stack profile:              %s (portal: http://localhost:%d)\n", cfg.Stack.Profile, cfg.Stack.PortalPort)
	return nil
}

func loadVault(explicit string) (*config.Config, error) {
	vaultPath, err := config.ResolveVaultPath(explicit)
	if err != nil {
		return nil, err
	}
	return config.Load(vaultPath)
}

// parseFlagsFlexible allows flags to appear either before or after positional arguments
// (e.g., `offl1ne takeout unpack ~/Downloads/takeout --delete-archives`).
func parseFlagsFlexible(fs *flag.FlagSet, args []string) error {
	var flagsOnly, positional []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flagsOnly = append(flagsOnly, a)
			if !strings.Contains(a, "=") {
				name := strings.TrimLeft(a, "-")
				f := fs.Lookup(name)
				if f != nil {
					if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
						if i+1 < len(args) {
							i++
							flagsOnly = append(flagsOnly, args[i])
						}
					}
				}
			}
		} else {
			positional = append(positional, a)
		}
	}
	return fs.Parse(append(flagsOnly, positional...))
}
