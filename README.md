# TechshareVN - Music Server for AI

[![License: AGPL v3](https://img.shields.io/badge/License-AGPL_v3-blue.svg)](./LICENSE)
[![Docker Multi-Arch](https://img.shields.io/badge/docker-linux%2Famd64%20%7C%20linux%2Farm64-2496ED.svg)](#khởi-chạy-nhanh-bằng-docker-compose)
[![Go 1.23](https://img.shields.io/badge/Go-1.23-00ADD8.svg)](https://go.dev/)

Máy chủ phát nhạc và streaming YouTube tự host (self-hosted) gọn nhẹ, hiệu năng cao, thiết kế riêng cho **loa thông minh Phicomm R1**, **loa AI Xiaozhi**, và các trợ lý AI tương thích.

Phát hành mã nguồn mở theo giấy phép **[GNU AGPL-3.0](./LICENSE)** — miễn phí cho cá nhân tự host trên NAS/Docker.

---

## Tính năng nổi bật

- **Backend Go thuần + Worker `yt-dlp` thường trực**: Xây dựng bằng Go 1.23 standard library (`CGO_ENABLED=0`), kết hợp tiến trình `yt-dlp` worker giữ sống liên tục để tìm kiếm và lấy luồng nhanh, độ trễ thấp.
- **1 Container Docker đa kiến trúc**: Hỗ trợ sẵn `linux/amd64` và `linux/arm64`, đóng gói đầy đủ `ffmpeg`, `deno`, `python3`, `yt-dlp[default]`. Chạy mượt trên VPS Linux, Synology/TrueNAS NAS, Raspberry Pi và Docker Desktop.
- **Giao diện Web Admin tích hợp sẵn (`/admin`)**: Quản lý toàn bộ hệ thống trực tiếp trên trình duyệt — không cần SSH hay chỉnh sửa file thủ công.
- **YouTube Video Player**: Xem và phát video trực tiếp với tùy chọn độ phân giải **`360p` / `480p` / `720p`** kèm chế độ **embed** gọn nhẹ.
- **Quản lý kho nhạc nội bộ**: Upload, duyệt và xóa file nhạc `MP3`, `FLAC`, `M4A` ngay trên giao diện Web Admin hoặc chép thẳng vào thư mục `./music`.
- **Quản lý `cookies.txt` an toàn**: Tải lên, kiểm tra trạng thái và xóa cookie YouTube ngay trong `/admin` để xử lý giới hạn độ tuổi / chống bot từ YouTube.
- **Quản lý thiết bị (v1.0.1+)**: Theo dõi thời gian thực thiết bị đang phát theo IP (đặt tên, chặn/mở chặn) và cấp **khóa truy cập riêng** (`/k/<ma-thiet-bi>`) cho từng loa/robot với giới hạn luồng, bật/tắt, đổi mã và thu hồi độc lập.
- **Tự cập nhật `yt-dlp` zero-downtime**: Nâng cấp `yt-dlp` trực tiếp trong `/data/ytdlp/.venv` mà không cần build lại Docker image hay ngắt dịch vụ.
- **Tự cập nhật App binary từ GitHub Releases**: Kiểm tra phiên bản mới, xác thực **SHA-256** qua `SHA256SUMS`, chạy supervisor với cơ chế **Auto-Rollback** nếu bản mới khởi động lỗi.

---

## Khởi chạy nhanh bằng Docker Compose

Yêu cầu: Docker & Docker Compose (Docker Engine / Docker Desktop / Container Manager trên Synology / Apps trên TrueNAS).

```bash
git clone https://github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI.git
cd TechshareVN-Music-Server-for-AI
docker compose up -d --build
```

> Hoặc nếu muốn dùng image build sẵn từ GHCR, hãy bỏ comment dòng `image:` và comment dòng `build: .` trong `docker-compose.yml`, sau đó chạy `docker compose up -d`.

Kiểm tra trạng thái hoạt động:

```bash
docker compose ps
curl http://127.0.0.1:8765/health
```

### Tương thích phần cứng
- **ZimaOS / ZimaBoard / ZimaBlade / ZimaCube** — xem **[Hướng dẫn cài đặt chi tiết trên ZimaOS](docs/HUONG_DAN_ZIMAOS.md)**
- **VPS / Server Linux** (`x86_64` / `arm64`)
- **NAS Synology / TrueNAS / Unraid** (mount `./data` và `./music` vào shared folder)
- **Raspberry Pi 4 / 5** (`linux/arm64`)
- **Windows / macOS** (Docker Desktop)

---

## Kết nối loa Phicomm R1 / Xiaozhi

Trong phần cấu hình máy chủ nhạc của loa Phicomm R1 hoặc firmware/server Xiaozhi, trỏ địa chỉ Music Server tới IP LAN (hoặc tên miền qua reverse proxy) của máy chạy container:

```text
http://<IP_MAY_CHU>:8765
```

Ví dụ trong mạng nội bộ: `http://192.168.1.50:8765`

Đảm bảo cổng TCP `8765` đã được mở trong tường lửa nội bộ (UFW/firewalld/NAS Firewall) nếu loa nằm cùng mạng LAN.

---

## Hướng dẫn Web Admin (`/admin`)

Truy cập trang quản trị tại:

```text
http://<IP_MAY_CHU>:8765/admin
```

### 1. Đăng nhập & bảo mật ban đầu
- Có thể đặt mật khẩu quản trị ngay khi chạy container thông qua biến môi trường `ADMIN_PASSWORD` trong `docker-compose.yml`.
- Khuyến nghị luôn đặt mật khẩu mạnh trước khi mở dịch vụ ra ngoài mạng LAN.

### 2. Upload và quản lý nhạc nội bộ (MP3 / FLAC / M4A)
- Mở mục thư viện nhạc trong `/admin` để **upload** hoặc **xóa** bài hát.
- Hoặc copy trực tiếp file nhạc vào thư mục `./music` trên máy host (đã mount vào `/data/music`).
- Các bài hát trong kho nội bộ có thể phát qua API `/library`, `/library/find`, `/library/stream` hoặc tìm kiếm trực tiếp.

### 3. Xuất & tải lên `cookies.txt` an toàn
Khi YouTube yêu cầu xác minh (lỗi *"Sign in to confirm you're not a bot"* hoặc video giới hạn độ tuổi), bạn có thể dùng `cookies.txt`:

1. Mở trình duyệt **ẩn danh (Incognito)**, đăng nhập một **tài khoản Google phụ** (khuyến nghị không dùng tài khoản chính).
2. Cài extension xuất cookie chuẩn Netscape (ví dụ: *Get cookies.txt LOCALLY*), truy cập `https://www.youtube.com/robots.txt`, rồi xuất file `cookies.txt`.
3. Đóng cửa sổ ẩn danh (không bấm Đăng xuất để cookie còn hiệu lực).
4. Vào `/admin` → mục **Cookies** → tải file `cookies.txt` lên.
5. **Bảo mật**: File `cookies.txt` được lưu nội bộ trong `./data/` (đã nằm trong `.gitignore` và `.dockerignore`). Không chia sẻ file này cho người khác và không commit lên Git.

### 4. Tự cập nhật `yt-dlp` và App binary
- **Cập nhật `yt-dlp`**: Nhấn nút cập nhật `yt-dlp` trong `/admin`. Bản mới được cài vào `/data/ytdlp/.venv` (persistent volume), không mất khi recreate container.
- **Cập nhật App binary**: Máy chủ kiểm tra bản phát hành mới nhất trên GitHub Releases (`music-server-linux-amd64` / `music-server-linux-arm64` + `SHA256SUMS`), kiểm tra mã băm SHA-256, lưu bản mới tại `/data/bin/music-server` và tự động **rollback** về bản cũ nếu kiểm tra sức khỏe thất bại.
- **Nếu bạn tự fork repository**: Đặt lại biến môi trường `GITHUB_REPO` trong `docker-compose.yml` thành `<ten-github-cua-ban>/<ten-repo-fork>` và đẩy tag `v*.*.*` (ví dụ `v1.0.1`) để GitHub Actions tự build binary, `SHA256SUMS` và Docker image multi-arch.

---

## Truy cập từ xa qua Cloudflare Tunnel / Nginx (`/k/<bridge_key>`)

> **Lưu ý:** Dự án **không** tự tích hợp hay khởi chạy Cloudflare Tunnel bên trong container. Việc mở kết nối từ xa hoàn toàn do người dùng tự cấu hình theo hạ tầng riêng.

Để bảo vệ các endpoint truy cập từ Internet khi dùng loa ở mạng khác hoặc kết nối với server Xiaozhi từ xa, hãy kết hợp đường dẫn bảo vệ theo khóa **`/k/<bridge_key>`** (xem/sao chép `bridge_key` trong `/admin` hoặc file `./data/config/bridge_key.txt`).

### Ví dụ cấu hình Cloudflare Tunnel
Trỏ hostname của bạn (ví dụ `music.example.com`) vào dịch vụ nội bộ:
- Service: `http://127.0.0.1:8765` (hoặc `http://techsharevn-music-server:8765` nếu `cloudflared` chạy chung mạng Docker).
- Trên loa / AI server, dùng URL dạng: `https://music.example.com/k/<bridge_key>`.

### Ví dụ cấu hình Nginx Reverse Proxy
```nginx
server {
    listen 443 ssl http2;
    server_name music.example.com;

    ssl_certificate     /etc/ssl/certs/fullchain.pem;
    ssl_certificate_key /etc/ssl/private/privkey.pem;

    client_max_body_size 100M;

    location / {
        proxy_pass http://127.0.0.1:8765;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_read_timeout 300s;
    }
}
```

---

## Tham chiếu API

> Khi truy cập qua cầu nối bảo mật, có thể thêm tiền tố `/k/<bridge_key>` trước các endpoint bên dưới (tùy theo cấu hình bảo vệ trong `/admin`).

| Endpoint | Phương thức | Mô tả |
| :--- | :---: | :--- |
| `/health` | `GET` | Kiểm tra trạng thái hoạt động (dùng cho Docker healthcheck & monitoring). |
| `/search` | `GET` | Tìm kiếm bài hát / video (tham số truy vấn theo từ khóa). |
| `/related` | `GET` | Lấy danh sách bài hát liên quan / đề xuất phát tiếp. |
| `/stream_pcm` | `GET` | Tìm kiếm theo `song`/`artist` và trả về JSON (`title`, `artist`, `id`, `audio_url`, `lan_audio_url`, `public_audio_url`, `lyric_url`) tương thích loa Xiaozhi & Phicomm R1. |
| `/stream.mp3` | `GET` | Phát luồng âm thanh định dạng MP3 (phù hợp Phicomm R1 / Xiaozhi). |
| `/proxy.mp3` | `GET` | Proxy và chuyển tiếp luồng âm thanh MP3 từ nguồn bên ngoài. |
| `/stream.mp4` | `GET` | Phát luồng video MP4 (`360p` / `480p` / `720p`) cho trình phát web. |
| `/video_play` | `GET` | Tìm video theo `q` (ưu tiên kho offline nếu `prefer_local=1`), trả về JSON gồm `video_url`, `lan_video_url`, `public_video_url`, `audio_url`, `lan_audio_url`, `public_audio_url`. |
| `/stream.mjpeg` | `GET` | Phát luồng MJPEG (`multipart/x-mixed-replace`) từ YouTube (`id`) hoặc kho offline (`f`). Tham số tự giới hạn: `w` (`120..480`, mặc định `288`), `h` (`90..320`, mặc định `192`), `fps` (`2..15`, mặc định `10`), `q` (`4..20`, mặc định `8`). |
| `/videos/search` | `GET` | Tìm kiếm gộp video trong kho offline và YouTube (`q`, `n` giới hạn `1..20`, mặc định `5`). |
| `/videos/audio.mp3` | `GET` | Trích xuất và phát luồng âm thanh MP3 (`24kHz`, mono, `96kbps`) từ video offline (`f`). |
| `/library` | `GET` | Liệt kê danh sách nhạc nội bộ trong `/data/music`. |
| `/library/find` | `GET` | Tìm kiếm nhanh bài hát trong thư viện nhạc nội bộ (có thêm `lan_audio_url`, `public_audio_url`). |
| `/library/stream` | `GET` | Phát trực tiếp một file nhạc trong thư viện nội bộ. |
| `/radio` | `GET` | Phát luồng radio / phát liên tục danh sách kênh được cấu hình. |

#### Chữ ký luồng ngắn hạn (`?st=<unix_exp>.<hmac>`) cho truy cập từ xa (v1.3.0+)

Khi cấu hình `PUBLIC_URL` (hoặc truy cập qua HTTPS reverse proxy), các trường `public_audio_url` và `public_video_url` được ký HMAC-SHA256 ngắn hạn (TTL `2 giờ`, ràng buộc chặt với `path` + `id`/`f`/`url`) thay vì nhúng `/k/<bridge_key>` vào URL công khai. Token `?st=` **chỉ** có hiệu lực trên 5 endpoint stream (`/stream.mp3`, `/proxy.mp3`, `/stream.mjpeg`, `/library/stream`, `/videos/audio.mp3`), vẫn tuân thủ danh sách chặn IP (`IsIPBlocked`), và **không** có quyền truy cập `/admin`, `/search`, `/stream_pcm`, `/video_play`, `/videos/search` hay `/api/*`.

---

## Biến môi trường (Environment Variables)

| Biến | Mặc định | Mô tả |
| :--- | :--- | :--- |
| `TZ` | `Asia/Ho_Chi_Minh` | Múi giờ của container và log. |
| `DATA_DIR` | `/data` | Thư mục lưu cấu hình, `bridge_key`, `cookies.txt`, binary & venv `yt-dlp`. |
| `MUSIC_DIR` | `/data/music` | Thư mục thư viện nhạc nội bộ (`MP3`, `FLAC`, `M4A`). |
| `GITHUB_REPO` | `vitinhthanhphat-png/TechshareVN-Music-Server-for-AI` | Repo GitHub dùng để kiểm tra và tải bản cập nhật tự động. |
| `MAX_STREAMS` | `6` | Số luồng streaming tối đa đồng thời. |
| `LAN_URL` | *(tùy chọn)* | Cố định địa chỉ LAN trả về cho thiết bị (ví dụ `http://192.168.1.50:8765`). |
| `PUBLIC_URL` | *(tùy chọn)* | Địa chỉ Public HTTPS (Cloudflare Tunnel / Domain, ví dụ `https://music.example.com`) để cấp URL có chữ ký `?st=` cho thiết bị ngoài mạng LAN. |
| `ADMIN_PASSWORD` | *(tùy chọn)* | Mật khẩu khởi tạo cho trang quản trị `/admin`. |

---

## Lưu ý bảo mật

- **Không công khai trực tiếp `/admin` ra Internet** mà không có mật khẩu mạnh và HTTPS (Cloudflare Tunnel / Nginx + TLS / WireGuard VPN).
- **Bảo vệ `bridge_key` và `cookies.txt`**: Tuyệt đối không đưa thư mục `./data/` lên Git công khai hoặc gửi cho bên thứ ba.
- **Tài khoản YouTube phụ**: Khi cần `cookies.txt`, nên dùng tài khoản phụ để tránh ảnh hưởng tới tài khoản Google cá nhân.
- **Phân quyền mạng**: Trong gia đình/LAN, có thể giới hạn chỉ các IP cần thiết được truy cập cổng `8765`.
- **Backup định kỳ**: Chỉ cần sao lưu 2 thư mục `./data` và `./music` là đủ để khôi phục toàn bộ cấu hình và kho nhạc.

---

## Cấu trúc thư mục dữ liệu

```text
.
├── data/          # Dữ liệu bền vững (config, bridge_key, cookies.txt, bin/, ytdlp/.venv)
└── music/         # Thư viện nhạc nội bộ của người dùng (MP3 / FLAC / M4A)
```

---

## Phát hành (CI/CD)

Workflow `.github/workflows/release.yml` tự động chạy khi đẩy tag `v*.*.*` hoặc kích hoạt thủ công (`workflow_dispatch`):
1. Chạy `go vet ./...`, `go test -race ./...` và kiểm tra cú pháp `worker/ytdlp_worker.py`.
2. Build static binary `music-server-linux-amd64`, `music-server-linux-arm64`, tạo `SHA256SUMS` và đăng lên GitHub Releases.
3. Build & push Docker image đa kiến trúc (`linux/amd64`, `linux/arm64`) lên GitHub Container Registry (`ghcr.io`).

---

## Giấy phép

Copyright © 2026 **TechshareVN**.

Dự án này được phát hành theo giấy phép **[GNU Affero General Public License v3.0 (AGPL-3.0-or-later)](./LICENSE)**:
- Miễn phí cho cá nhân, gia đình và cộng đồng tự triển khai (self-host) trên PC, NAS, Raspberry Pi hoặc VPS.
- Mọi tổ chức/cá nhân chỉnh sửa mã nguồn và vận hành thành dịch vụ mạng (SaaS / máy chủ công cộng) cho người dùng khác **bắt buộc phải công khai lại toàn bộ mã nguồn đã sửa đổi** theo cùng giấy phép AGPL-3.0.
- Các đơn vị có nhu cầu tích hợp mã đóng hoặc cấp phép thương mại riêng (*Commercial / Dual License*), vui lòng liên hệ **TechshareVN**.
