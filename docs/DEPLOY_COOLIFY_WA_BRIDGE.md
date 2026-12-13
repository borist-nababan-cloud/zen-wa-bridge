# Panduan Deployment Coolify — `zen-wa-bridge` (WhatsApp Outlet CRM Bridge)

Dokumen ini menjelaskan langkah pemasangan layanan **Go `whatsmeow` Bridge (`backend\wa-bridge`)** di **Coolify** serta penyambungannya dengan **Supabase Edge Function (`crm-wa-proxy`)** untuk **Staging (`latihan-whmapp.zenfamilyspa.id`)** terlebih dahulu sebelum Production.

---

## 1. Arsitektur Keamanan & Penyimpanan
- **Konsumsi RAM:** ~25–60 MB untuk 10+ sesi outlet (ditetapkan batas aman `256 MB` di Docker).
- **Volume Persisten Wajib (`/data`):** Kredensial sesi *Linked Device* setiap outlet disimpan di `/data/sessions/<kode_outlet>.db` (SQLite WAL). Jika volume `/data` terpasang persisten di Coolify, **redeploy container tidak akan memutus sesi maupun meminta scan QR ulang**.
- **Isolasi Rahasia:** Frontend React WHMS **tidak pernah** berkomunikasi langsung dengan `zen-wa-bridge` maupun menyimpan `BRIDGE_SECRET`. Seluruh perintah kontrol dan pengiriman pesan melewati Edge Function **`crm-wa-proxy`** dengan autentikasi JWT Supabase dan validasi ketat Role (`5, 6, 8, 13, 14, 19`).

---

## 2. Langkah Deploy di Coolify (Tahap Staging)

1. **Siapkan Repositori / Sumber Build:**
   - Arahkan resource Docker di Coolify ke folder `backend/wa-bridge` (atau repositori khusus `zen-wa-bridge` jika dipisah).
   - **Build Pack:** `Dockerfile`
   - **Port Exposes:** `8085`
   - **Domain (Staging):** `https://trial-wabridge.zenfamilyspa.id` *(atau cukup jaringan internal Docker Coolify bila 1 server dengan Supabase/proxy; jika Supabase Cloud memanggil lewat HTTPS, gunakan domain HTTPS `https://trial-wabridge.zenfamilyspa.id`)*.

2. **Pasang Persistent Storage (WAJIB):**
   - Pada tab **Storages / Volumes** di Coolify, tambahkan **Volume Mount**:
     - **Name:** `zen-wa-bridge-staging-data`
     - **Destination Path:** `/data`

3. **Isi Environment Variables (Staging):**
   ```env
   TZ=Asia/Jakarta
   PORT=8085
   DATA_DIR=/data
   BRIDGE_SECRET=<buat_string_acak_panjang_64_karakter>
   SUPABASE_URL=https://okchlapizmhoueeeldrh.supabase.co
   SUPABASE_SERVICE_ROLE_KEY=<SUPABASE_SERVICE_ROLE_KEY_STAGING>
   MAX_MEDIA_BYTES=5242880
   MAX_OUTBOUND_PER_MIN=20
   DEVICE_OS_NAME=Zen WHM CRM (Staging)
   ```

4. **Deploy & Verifikasi Healthcheck:**
   - Klik **Deploy** di Coolify.
   - Pastikan log menampilkan `[BRIDGE] zen-wa-bridge listening on :8085 (data_dir=/data)` dan endpoint `GET https://trial-wabridge.zenfamilyspa.id/healthz` mengembalikan `{"status":"ok","active_sessions":0}`.

---

## 3. Set Secret pada Supabase Staging (`okchlapizmhoueeeldrh`)

Setelah `zen-wa-bridge` Staging aktif, set 2 secret pada project Supabase Staging agar Edge Function **`crm-wa-proxy`** dapat menghubungi bridge:

```powershell
$bin = "d:\BEN\Zen\WORK_SPACE\backend\supabase\node_modules\supabase\bin\supabase.exe"
& $bin secrets set WA_BRIDGE_URL=https://trial-wabridge.zenfamilyspa.id WA_BRIDGE_SECRET=<BRIDGE_SECRET_YANG_SAMA> --project-ref okchlapizmhoueeeldrh --workdir d:\BEN\Zen\WORK_SPACE\backend\supabase
```

---

## 4. Uji Coba Staging (1–2 Nomor Uji Coba)
1. Login ke **`https://latihan-whmapp.zenfamilyspa.id`** dengan akun **Role `19` (Resepsionis)** cabang uji coba.
2. Buka menu **CRM > WhatsApp Outlet**.
3. Klik **Hubungkan WhatsApp (Scan QR)** $\rightarrow$ pindai QR dengan nomor WA uji coba (Menu *Perangkat Tertaut / Linked Devices* di HP).
4. Uji:
   - Kirim chat teks & gambar/dokumen dari HP tamu ke nomor uji coba $\rightarrow$ cek masuk real-time, auto-lookup member `ZM-*`, dan simpan media di bucket privat `crm-wa-media`.
   - Balas dari WHM sebagai Role `19` dan Role `6` $\rightarrow$ cek audit nama pengirim (`Dikirim oleh: ...`).
   - Klik **Buat Booking** (Role `19`) $\rightarrow$ cek modal `BookingFormDialog` terisi otomatis.
   - Uji akun **Role `5`, `8`, `13`, `14`** $\rightarrow$ pastikan mode Baca-Saja, Role `14` terkunci cabangnya sendiri, Role `18` ditolak, dan hanya Role `19` & `8` yang memiliki tombol Putuskan Koneksi.
5. Setelah stabil, baru lanjutkan deployment terpisah untuk **Production (`ihdlwogvjfgawgsalgng` + `https://wabridge.zenfamilyspa.id`)** dengan **pilot 1 cabang terlebih dahulu**.
