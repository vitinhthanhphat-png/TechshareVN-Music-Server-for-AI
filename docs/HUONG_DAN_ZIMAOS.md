# Hướng dẫn cài đặt TechshareVN - Music Server for AI trên ZimaOS

Tài liệu này hướng dẫn từng bước cài đặt **TechshareVN - Music Server for AI** lên **ZimaOS** (hỗ trợ cả thiết bị `x86_64` như ZimaBoard/ZimaBlade/ZimaCube/PC cũ lẫn `ARM64`).

---

## Bước 0: Bật Public cho Docker Image trên GitHub (chỉ làm 1 lần)

> Nếu bỏ qua bước này, ZimaOS có thể báo lỗi `unauthorized` khi kéo image từ `ghcr.io`.

1. Mở trang repository: https://github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI
2. Ở cột bên phải mục **Packages**, bấm vào **`techsharevn-music-server-for-ai`**.
3. Chọn **Package settings** (góc phải dưới) → kéo xuống mục **Danger Zone** → **Change visibility** → chọn **Public** → xác nhận.

---

## Bước 1: Cài trực tiếp trên giao diện Web của ZimaOS (Khuyên dùng)

1. Mở giao diện web **ZimaOS** trên trình duyệt (`http://<IP-ZimaOS>`).
2. Trên màn hình chính, bấm dấu **`+`** (góc phải trên vùng ứng dụng) hoặc mở **App Store** → chọn **Install a customized app** (*Cài ứng dụng tùy chỉnh*).
3. Ở góc phải trên hộp thoại mới mở, bấm nút **Import** (biểu tượng nhập file/YAML) → chọn tab **Docker Compose**.
4. Dán đoạn YAML sau vào ô nhập rồi bấm **Submit**:

```yaml
name: techsharevn-music-server
services:
  music-server:
    image: ghcr.io/vitinhthanhphat-png/techsharevn-music-server-for-ai:latest
    container_name: techsharevn-music-server
    restart: unless-stopped
    ports:
      - target: 8765
        published: "8765"
        protocol: tcp
    volumes:
      - type: bind
        source: /DATA/AppData/techsharevn-music-server/data
        target: /data
      - type: bind
        source: /DATA/AppData/techsharevn-music-server/music
        target: /data/music
    environment:
      - TZ=Asia/Ho_Chi_Minh
      - DATA_DIR=/data
      - MUSIC_DIR=/data/music
      - GITHUB_REPO=vitinhthanhphat-png/TechshareVN-Music-Server-for-AI
      - MAX_STREAMS=6
    logging:
      driver: json-file
      options:
        max-size: "10m"
        max-file: "3"
```

5. ZimaOS sẽ tự điền sẵn các ô cấu hình. Kiểm tra/chỉnh nhẹ 3 mục sau (nếu cần):
   - **Title:** `TechshareVN Music Server`
   - **Web UI:** cổng `8765`, đường dẫn `/admin` (để bấm thẳng vào icon trên màn hình ZimaOS là mở ngay trang quản trị).
   - **Volumes:**
     - `/DATA/AppData/techsharevn-music-server/data` → `/data` *(lưu cấu hình, mật khẩu, `cookies.txt`, `yt-dlp` và binary tự cập nhật)*.
     - `/DATA/AppData/techsharevn-music-server/music` → `/data/music` *(có thể đổi sang `/DATA/Media/Music` nếu muốn dùng chung thư mục nhạc sẵn có trên ZimaOS)*.
6. Bấm **Install** và chờ ZimaOS kéo image và khởi chạy (khoảng 1–2 phút tùy tốc độ mạng).

---

## Bước 2: Thiết lập lần đầu trên Web Admin

1. Bấm vào icon app trên ZimaOS hoặc truy cập trực tiếp:
   **`http://<IP-ZimaOS>:8765/admin`**
2. Đặt **mật khẩu quản trị** (tối thiểu 6 ký tự) trong lần mở đầu tiên.
3. Trên giao diện quản trị:
   - **Tab Tổng quan:** Copy địa chỉ loa dạng `http://<IP-ZimaOS>:8765`.
   - **Tab YouTube & Video:** Thử tìm 1 bài hát, bấm **Xem Video** (`360p`/`480p`/`720p`) hoặc **Nghe Audio** để xác nhận máy chủ hoạt động ổn định.
   - **Tab Kho nhạc:** Kéo-thả upload nhạc `.mp3`/`.flac`/`.m4a`/`.wav`/`.ogg`/`.opus`/`.aac` trực tiếp trên web (hoặc chép thẳng vào `/DATA/AppData/techsharevn-music-server/music` bằng ứng dụng **Files** của ZimaOS).
   - **Tab YouTube Cookies** *(tùy chọn)*: Chỉ cần nạp `cookies.txt` nếu YouTube báo chặn bot.

---

## Bước 3: Kết nối với loa Phicomm R1 / Robot Xiaozhi

1. Mở trang cấu hình của loa tại `http://<IP-loa>:8088` (cùng mạng LAN với ZimaOS).
2. Vào mục **Máy chủ nhạc**, dán địa chỉ:
   **`http://<IP-ZimaOS>:8765`**
3. Bấm **Lưu**, sau đó gọi thử *"Hi Mimi, mở bài ..."* để kiểm tra.

---

## Bước 4: Tự cập nhật sau này (không cần cài lại trên ZimaOS)

- **Cập nhật `yt-dlp`:** Vào **`http://<IP-ZimaOS>:8765/admin`** → tab **Cập nhật** → bấm **Cập nhật `yt-dlp` ngay** (hoặc bật lịch tự cập nhật hằng ngày lúc `03:00` — không làm ngắt nhạc đang phát).
- **Cập nhật mã nguồn App:** Khi có bản phát hành mới (ví dụ `v1.0.1`) trên GitHub, vào tab **Cập nhật** → **Kiểm tra** → **Cập nhật App ngay**. Container sẽ tự tải binary đúng kiến trúc CPU, xác thực `SHA256SUMS`, chạy kiểm tra nhanh rồi khởi động lại trong ~2 giây (tự rollback nếu bản mới gặp sự cố).

---

## Cách thay thế: Cài qua SSH trên ZimaOS (tự build từ mã nguồn)

Bật SSH trong **ZimaOS → Settings → General → Developer mode → SSH Access**, sau đó đăng nhập và chạy:

```bash
mkdir -p /DATA/AppData/techsharevn-music-server
cd /DATA/AppData/techsharevn-music-server
git clone https://github.com/vitinhthanhphat-png/TechshareVN-Music-Server-for-AI.git app
cd app
docker compose up -d --build
```

Kiểm tra log khi cần xử lý sự cố:

```bash
docker logs -f techsharevn-music-server
```

---

## Mẹo nhỏ khi chạy trên ZimaOS

- **Đặt IP tĩnh cho ZimaOS** (qua DHCP Reservation trên Router hoặc trong **ZimaOS → Settings → Network**) để địa chỉ `http://<IP-ZimaOS>:8765` đã cấu hình trên loa không bị đổi sau khi khởi động lại/mất điện.
- **Mở truy cập từ xa qua Internet (tùy chọn):** Khi cấu hình Cloudflare Tunnel / Nginx Proxy Manager của riêng bạn, hãy lấy đường dẫn có khóa bảo mật dạng **`https://<ten-mien-cua-ban>/k/<bridge_key>`** ở tab **Tổng quan** trong `/admin`. Không port-forward trực tiếp cổng `8765` ra Internet.
