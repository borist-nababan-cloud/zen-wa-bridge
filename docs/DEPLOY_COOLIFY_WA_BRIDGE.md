# Panduan Deployment Coolify — `zen-wa-bridge` (WhatsApp Outlet CRM Bridge)

Dokumen ini menjelaskan langkah pemasangan layanan **Go `whatsmeow` Bridge** dari repositori resmi **`https://github.com/borist-nababan-cloud/zen-wa-bridge.git`** (branch `main`) di **Coolify**, penyambungan ke **Supabase Edge Function (`crm-wa-proxy`)**, pengujian pada **Staging (`latihan-whmapp.zenfamilyspa.id`)**, serta persiapan **Production** secara bertahap.

---

## 1. Arsitektur Keamanan, Memori & Penyimpanan
- **Konsumsi RAM:** ~25–60 MB untuk 10+ sesi outlet. Tetapkan batas memori container **`256 MB`** di Coolify agar aman bagi container lain di VPS.
- **Volume Persisten Wajib (`/data`):** Kredensial sesi *Linked Device* setiap outlet disimpan terpisah di `/data/sessions/<kode_outlet>.db` (SQLite WAL). Selama volume `/data` terpasang persisten di Coolify, **redeploy atau restart container tidak akan memutus sesi maupun meminta scan QR ulang**.
- **User Non-Root (`UID 1001`):** Container berjalan sebagai user `zenbridge` (`UID 1001`, `GID 1001`) dengan direktori `/data/sessions`.
- **Isolasi Rahasia:** Frontend React WHMS **tidak pernah** berkomunikasi langsung dengan `zen-wa-bridge` maupun menyimpan `BRIDGE_SECRET`. Seluruh perintah kontrol dan pengiriman pesan melewati Edge Function **`crm-wa-proxy`** dengan autentikasi JWT Supabase serta penegakan RBAC ketat (`Role 5, 6, 8, 13, 14, 19`).

---

## 2. Ringkasan Konfigurasi Lingkungan (Staging vs Production)

| Komponen | Staging (Uji Coba Saat Ini) | Production (Setelah Uji Coba Stabil) |
| :--- | :--- | :--- |
| **Git Repository** | `https://github.com/borist-nababan-cloud/zen-wa-bridge.git` (`main`) | `https://github.com/borist-nababan-cloud/zen-wa-bridge.git` (`main`) |
| **Domain Bridge** | `https://trial-wabridge.zenfamilyspa.id` | `https://wabridge.zenfamilyspa.id` |
| **Supabase Project** | `okchlapizmhoueeeldrh` (`https://okchlapizmhoueeeldrh.supabase.co`) | `ihdlwogvjfgawgsalgng` (`https://ihdlwogvjfgawgsalgng.supabase.co`) |
| **WHM App URL** | `https://latihan-whmapp.zenfamilyspa.id` | `https://whmapp.zenfamilyspa.id` |
| **Volume Name** | `zen-wa-bridge-staging-data` $\rightarrow$ `/data` | `zen-wa-bridge-prod-data` $\rightarrow$ `/data` |
| **`DEVICE_OS_NAME`** | `Zen WHM CRM (Staging)` | `Zen WHM CRM` |

> **Penting:** Gunakan **volume terpisah** dan **`BRIDGE_SECRET` yang berbeda** antara Staging dan Production agar sesi pengujian tidak pernah bercampur dengan sesi cabang live.

---

## 3. Membuat `BRIDGE_SECRET` Acak (PowerShell)

Jalankan perintah ini di PowerShell untuk menghasilkan secret acak 64 karakter hex:

```powershell
-join ((1..32) | ForEach-Object { '{0:x2}' -f (Get-Random -Maximum 256) })
```

Simpan hasilnya; nilai ini harus **sama persis** antara Environment Variable `BRIDGE_SECRET` di Coolify dan Secret `WA_BRIDGE_SECRET` di Supabase Edge Function.

---

## 4. Langkah Deploy di Coolify (Tahap Staging)

1. **Tambah Resource Baru di Coolify:**
   - Pilih **+ New Resource** $\rightarrow$ **Private Repository (GitHub App)** atau **Public Repository**.
   - **Repository:** `https://github.com/borist-nababan-cloud/zen-wa-bridge.git`
   - **Branch:** `main`
   - **Build Pack:** `Dockerfile`
   - **Base Directory:** `/`
   - **Dockerfile Location:** `/Dockerfile`

2. **Konfigurasi Network & Domain:**
   - **Domains:** `https://trial-wabridge.zenfamilyspa.id` *(pastikan DNS A record `trial-wabridge.zenfamilyspa.id` mengarah ke IP VPS Coolify dan SSL/Let's Encrypt aktif, karena Supabase Edge Function memanggil lewat HTTPS)*.
   - **Ports Exposes:** `8085`
   - **Healthcheck Path:** `/healthz` (Port `8085`, Method `GET`, ekspektasi HTTP `200`).

3. **Pasang Persistent Storage (WAJIB):**
   - Buka tab **Storages / Volumes** $\rightarrow$ **+ Add Volume Mount**:
     - **Name:** `zen-wa-bridge-staging-data`
     - **Destination Path:** `/data`

4. **Atur Resource Limits:**
   - **Memory Limit:** `256m` (opsional CPU limit `0.5`).

5. **Isi Environment Variables (Staging):**
   ```env
   TZ=Asia/Jakarta
   PORT=8085
   DATA_DIR=/data
   BRIDGE_SECRET=4daace7dc560f8ada55a46f05093db54c0dbec569b8d7f38761cad25d4478b2b
   SUPABASE_URL=https://okchlapizmhoueeeldrh.supabase.co
   SUPABASE_SERVICE_ROLE_KEY=<Secret key (sb_secret_...) atau service_role JWT dari API Keys Staging>
   MAX_MEDIA_BYTES=5242880
   MAX_OUTBOUND_PER_MIN=20
   DEVICE_OS_NAME=Zen WHM CRM (Staging)
   ```

6. **Deploy & Verifikasi Healthcheck:**
   - Klik **Deploy** di Coolify.
   - Periksa log startup menampilkan: `[BRIDGE] zen-wa-bridge listening on :8085 (data_dir=/data)`.
   - Uji endpoint publik dari terminal:
     ```powershell
     Invoke-RestMethod -Uri "https://trial-wabridge.zenfamilyspa.id/healthz"
     ```
     Harus mengembalikan JSON: `{"active_sessions":0,"status":"ok"}`.
   - Pastikan endpoint `/api/*` menolak akses tanpa header secret (harus mengembalikan HTTP `401`):
     ```powershell
     Invoke-WebRequest -Uri "https://trial-wabridge.zenfamilyspa.id/api/sessions/status?kode_outlet=101" -UseBasicParsing
     ```

---

## 5. Set Secret pada Supabase Staging (`okchlapizmhoueeeldrh`)

Setelah `https://trial-wabridge.zenfamilyspa.id/healthz` merespons `200 OK`, daftarkan 2 secret pada project Supabase Staging agar Edge Function **`crm-wa-proxy`** dapat meneruskan perintah ke bridge:

```powershell
$bin = "d:\BEN\Zen\WORK_SPACE\backend\supabase\node_modules\supabase\bin\supabase.exe"
& $bin secrets set WA_BRIDGE_URL=https://trial-wabridge.zenfamilyspa.id WA_BRIDGE_SECRET=<BRIDGE_SECRET_STAGING> --project-ref okchlapizmhoueeeldrh --workdir d:\BEN\Zen\WORK_SPACE\backend\supabase
```

*(Catatan: jika pada PowerShell lokal muncul galat sertifikat SSL proxy, bersihkan variabel sesi terlebih dahulu dengan `Remove-Item Env:https_proxy, Env:SSL_CERT_FILE -ErrorAction SilentlyContinue` atau set melalui Supabase Studio $\rightarrow$ Edge Functions $\rightarrow$ Secrets).*

---

## 6. Uji Coba End-to-End di Staging (1–2 Nomor Uji Coba)

1. Pastikan **WHMS App Staging (`https://latihan-whmapp.zenfamilyspa.id`)** sudah ter-deploy dari commit terbaru `zen-warehouse-management`.
2. Login sebagai **Role `19` (Resepsionis)** cabang uji coba, lalu buka menu **CRM > WhatsApp Outlet**.
3. Klik **Hubungkan WhatsApp (Scan QR)** $\rightarrow$ pindai QR dengan nomor WA uji coba (bukan nomor operasional cabang resmi) melalui menu *Perangkat Tertaut / Linked Devices*.
4. Verifikasi seluruh skenario berikut:
   - **Pesan Masuk 1-on-1:** Kirim teks, gambar, dan dokumen PDF dari HP lain $\rightarrow$ masuk real-time ke WHM, chat grup/status tidak ikut masuk, nomor member `web_members` otomatis menampilkan badge `ZM-*` & *Wellness Profile*, dan media tersimpan di bucket privat `crm-wa-media`.
   - **Balas & Audit Trail:** Balas sebagai **Role `19`** dan **Role `6`** $\rightarrow$ bubble keluar menampilkan `Dikirim oleh: <Nama Staf>`. Balas langsung dari HP uji coba $\rightarrow$ tampil sebagai `Dikirim dari: HP Outlet`.
   - **Buat Booking (Role `19`):** Klik **Buat Booking** $\rightarrow$ modal `BookingFormDialog` terbuka dengan nama, nomor WA, dan data member terisi otomatis.
   - **Uji RBAC Role Pusat & Pengawas:**
     - **Role `5`, `13`:** dropdown cabang aktif tampil, seluruh chat **Baca-Saja** (tidak ada kotak balas, Scan QR, Putuskan Koneksi, atau Buat Booking, serta tidak menghapus badge *unread*).
     - **Role `14`:** cabang terkunci ke `kode_outlet` sendiri & **Baca-Saja**.
     - **Role `8` (`SUPERUSER`):** pemilih semua cabang, chat **Baca-Saja**, namun tombol **Putuskan Koneksi** tersedia.
     - **Role `18` (`web_admin`):** menu tidak muncul dan akses langsung ke `/crm/whatsapp-outlet` ditolak.
   - **Uji Persistensi Redeploy:** Klik *Restart/Redeploy* container `zen-wa-bridge` di Coolify $\rightarrow$ status cabang kembali `CONNECTED` otomatis tanpa perlu scan QR ulang.

---

## 7. Checklist Rollout Production (Pilot 1 Cabang Terlebih Dahulu)

Jalankan langkah ini **hanya setelah Staging lulus 100%**:
1. Deploy migrasi `20261214010000_create_crm_whatsapp_bridge_schema.sql` dan Edge Function `crm-wa-proxy` ke Supabase Production (`ihdlwogvjfgawgsalgng`).
2. Buat resource baru di Coolify untuk Production dari repo `https://github.com/borist-nababan-cloud/zen-wa-bridge.git` dengan domain `https://wabridge.zenfamilyspa.id`, volume `zen-wa-bridge-prod-data:/data`, `SUPABASE_URL=https://ihdlwogvjfgawgsalgng.supabase.co`, dan `BRIDGE_SECRET` khusus Production.
3. Set secrets `WA_BRIDGE_URL=https://wabridge.zenfamilyspa.id` dan `WA_BRIDGE_SECRET=<BRIDGE_SECRET_PROD>` di Supabase Production (`ihdlwogvjfgawgsalgng`).
4. Redeploy WHMS Production (`https://whmapp.zenfamilyspa.id/`).
5. Lakukan **pilot 1 cabang** selama beberapa hari sebelum mengaktifkan sisa 9+ cabang.

---

## 8. Pemeliharaan & Troubleshooting

* **Pembaruan Protokol WhatsApp (`whatsmeow`):** Karena `Dockerfile` mengambil versi terbaru `go.mau.fi/whatsmeow@latest` saat build, jika suatu saat WhatsApp memperbarui protokol dan muncul kendala koneksi/QR, cukup klik **Force Rebuild (without cache)** di Coolify. Volume `/data` tetap aman sehingga sesi yang masih valid tidak hilang.
* **Error Izin Tulis `/data/sessions` (`permission denied`):** Jika Coolify me-mount volume host dengan kepemilikan `root`, pastikan direktori volume di host dimiliki oleh UID/GID `1001` (`chown -R 1001:1001 <path_volume_host>`).
* **Error `503 Layanan WhatsApp Bridge belum dikonfigurasi`:** Pastikan kedua secret `WA_BRIDGE_URL` dan `WA_BRIDGE_SECRET` sudah diset di Supabase project yang sesuai (**Staging** `okchlapizmhoueeeldrh`).
* **Pemantauan via Zen Watchdogs:** Container `zen-wa-bridge` dapat langsung dipantau di menu `/watchdogs` pada `frontend\worklogs` (penggunaan RAM normal ~25–60 MB).
