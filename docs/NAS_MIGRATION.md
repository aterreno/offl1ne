# Moving Your `offl1ne` Vault to a NAS (and NAS Firmware / OS Options)

Everything in an `offl1ne` vault uses **relative paths** inside `<vault>/stack/docker-compose.yml` and `<vault>/stack/.env`, and stores your real personal files in plain folders (`data/drive`, `data/photos`, `data/mail`, `data/contacts`, `data/calendar`).

That means you can start on your Mac + external SSD today and move your entire digital life to a NAS later in minutes.

---

## 1. Do You Need to Patch Your NAS Firmware?

Usually **no**—and patching proprietary vendor firmware from scratch is rarely necessary. Depending on what NAS hardware you have, pick the cleanest path:

| Your NAS Hardware | Recommended Path | Notes |
| :--- | :--- | :--- |
| **Synology (Plus/+ series)**, **QNAP (x86/ARM64)**, **UGREEN NASync**, **Asustor**, **TerraMaster** | **Keep stock OS + run Docker Compose** | Install Container Manager / Docker on the NAS. Zero firmware risk, full RAID & hardware fan control stays intact. |
| **x86_64 NAS with locked/bloated OS** (UGREEN, TerraMaster, QNAP x86, old PC / mini-PC) | **Replace OS with TrueNAS SCALE or OpenMediaVault (OMV)** | Boots standard Debian Linux with native Docker, ZFS/mdadm RAID, SMB/NFS, and zero vendor lock-in. |
| **Older ARM NAS** (WD My Cloud, older Synology J-series, Buffalo, D-Link) | **Check Debian/OpenWrt support OR use it purely as dumb SMB/NFS storage** | Many older 32-bit ARM NAS devices lack RAM (512MB–1GB) for Immich ML + Nextcloud + Collabora. Instead of fighting custom firmware, keep the NAS as a simple RAID storage target and attach a **$100–$150 N100 mini-PC** (running Debian/OMV + Docker) mounted over 1GbE/2.5GbE! |

> **Hardware sweet spot for the full Google Suite stack (Immich + Nextcloud + Collabora):**
> - **RAM:** 8 GB minimum (16 GB comfortable for Immich ML + Collabora).
> - **CPU:** Any modern x86_64 (Intel N100 / Celeron / Core) or 64-bit ARM (Raspberry Pi 5 / RK3588).
> - **Storage:** Put `stack/volumes/*-postgres` on an SSD if possible; large `data/photos` and `data/drive` live happily on spinning HDD RAID.

---

## 2. Migrating Your Vault from Mac / External Drive to the NAS

1. **Stop the local stack cleanly** (so Postgres databases flush safely):
   ```bash
   offl1ne stack down
   ```

2. **Copy the vault folder to your NAS** (over SMB, `rsync`, or plug the external SSD directly into the NAS USB port):
   ```bash
   rsync -avh --progress /Volumes/ExternalSSD/offl1ne-vault/ user@nas-ip:/srv/offl1ne-vault/
   ```

3. **Copy the Linux `offl1ne` binary onto the NAS** (optional — you can also run `docker compose` directly):
   ```bash
   # Build on your Mac:
   make build-all
   # Copy linux-amd64 (Intel/AMD NAS) or linux-arm64 (ARM64 NAS / Pi 5):
   scp dist/offl1ne-linux-amd64 user@nas-ip:/usr/local/bin/offl1ne
   ```

4. **Update `NEXTCLOUD_TRUSTED_DOMAINS`** in `<vault>/stack/docker-compose.yml` to include your NAS LAN IP or `.local` hostname (e.g., `192.168.1.50 nas.local`).

5. **Start the stack on the NAS:**
   ```bash
   cd /srv/offl1ne-vault/stack
   docker compose up -d
   ```

6. Open `http://<nas-ip>:8000` from any phone or laptop on your home Wi-Fi—the Portal links automatically adapt to your NAS IP!

---

## 3. Going Truly Offline (Pre-Caching Docker Images)

If you want to survive extended internet outages (or set up an air-gapped NAS):

```bash
# While online, pull and export all container images to a single tarball inside your vault:
cd <vault>/stack
docker compose pull
docker save $(docker compose config --images) | gzip > ../state/offl1ne-images.tar.gz

# Later, completely offline, load them onto any machine/NAS:
gunzip -c ../state/offl1ne-images.tar.gz | docker load
```

Also let **Immich Machine Learning** run its initial indexing once while online so its CLIP & facial recognition model weights are cached inside the `immich_model_cache` volume for 100% offline smart search afterwards.
