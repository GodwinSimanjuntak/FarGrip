// Tes gerbang.h di Linux: cc -O1 -Wall -Wextra -o uji-gerbang uji-gerbang.c && ./uji-gerbang
#include <stdio.h>
#include <stdlib.h>

#include "gerbang.h"

static int gagal;
#define HARUS(syarat, ...) do { if (!(syarat)) { gagal++; printf("GAGAL %s:%d: ", __func__, __LINE__); printf(__VA_ARGS__); printf("\n"); } } while (0)

typedef struct Hasil { int baru, ulangan; int64_t telat, jeda, terakhir; } Hasil;

// jalankan gerbang dari t0 selama lama; layarnya berubah tiap jarak (0 = diam), goyang acak sampai goyang. besar = ukuran ulangan ke-n
static Hasil jalankan(Gerbang *g, int64_t t0, int64_t lama, int64_t jarak, int goyang, int (*besar)(int))
{
    Hasil h = { .terakhir = -1 };
    int64_t t = t0, muncul = jarak ? t0 : GERBANG_KOSONG, tertahan = 0;
    int n = 0, ulang = 0;
    while (t < t0 + lama) {
        int64_t w = gerbang_tunggu(g, t);
        if (w && muncul <= t + (w == GERBANG_KOSONG ? lama : w)) { // gambar baru lebih dulu
            if (t < muncul)
                t = muncul;
            if (t >= t0 + lama)
                break;
            int lewat = gerbang_datang(g, t);
            n++;
            muncul = t0 + n * jarak + (goyang ? rand() % goyang : 0);
            if (!lewat) {
                tertahan = t;
                continue;
            }
            tertahan = t;
        } else {
            if (w == GERBANG_KOSONG)
                break;
            t += w;
            if (t >= t0 + lama)
                break;
            if (!gerbang_kirim(g, t)) {
                h.ulangan++;
                gerbang_besar(g, besar ? besar(ulang++) : 100, 0);
                continue;
            }
        }
        h.baru++;
        ulang = 0;
        if (t - tertahan > h.telat)
            h.telat = t - tertahan;
        if (h.terakhir >= 0 && t - h.terakhir > h.jeda)
            h.jeda = t - h.terakhir;
        h.terakhir = t;
        gerbang_besar(g, 50000, 1);
    }
    return h;
}

static int tajam10(int n) { return n < 10 ? 20000 : 80; }
static int gemuk(int n) { (void)n; return 100000; }

static void monitor_dan_fps(void)
{
    static const struct { double hz; int fps, sedikit, banyak; } k[] = {
        { 60, 60, 598, 601 }, { 59.94, 60, 597, 600 }, { 60.5, 60, 602, 606 }, { 144, 144, 1435, 1441 }, { 143.98, 144, 1435, 1441 },
        { 120, 120, 1195, 1201 }, { 240, 240, 2390, 2401 }, { 144, 60, 580, 640 }, { 60, 30, 295, 330 }, { 144, 120, 1100, 1270 }, { 75, 60, 590, 640 },
    };
    for (unsigned i = 0; i < sizeof k / sizeof *k; i++) {
        Gerbang g;
        gerbang_mulai(&g, k[i].fps, 24, 1024 * 768);
        Hasil h = jalankan(&g, 5000000, 10000000, (int64_t)(1e6 / k[i].hz), 800, NULL);
        HARUS(h.baru >= k[i].sedikit && h.baru <= k[i].banyak, "%.2f Hz di %d fps: %d gambar", k[i].hz, k[i].fps, h.baru);
        HARUS(h.ulangan == 0, "%.2f Hz di %d fps: %d ulangan selagi bergerak", k[i].hz, k[i].fps, h.ulangan);
        HARUS(h.telat <= 1000000 / k[i].fps, "%.2f Hz di %d fps: gambar tertahan %lld µs", k[i].hz, k[i].fps, (long long)h.telat);
        if (k[i].hz <= k[i].fps * 1.02)
            HARUS(h.telat == 0, "%.2f Hz di %d fps: tertahan %lld µs padahal muat", k[i].hz, k[i].fps, (long long)h.telat);
    }
}

static void diam(void)
{
    Gerbang g;
    gerbang_mulai(&g, 60, 24, 1024 * 768);
    HARUS(gerbang_tunggu(&g, 0) == GERBANG_KOSONG, "belum ada gambar, tetapi ada yang harus dikirim");
    HARUS(gerbang_datang(&g, 1000) == 1, "gambar pertama ditahan");
    HARUS(gerbang_tunggu(&g, 1000) == GERBANG_SUNYI, "ulangan pertama sesudah %lld µs", (long long)gerbang_tunggu(&g, 1000));
    gerbang_besar(&g, 60000, 1);
    Hasil h = jalankan(&g, 1000, 1000000, 0, 0, tajam10);
    HARUS(h.ulangan == 13, "ditajamkan 10 ulangan lalu 3 yang kosong, ternyata %d", h.ulangan);
    h = jalankan(&g, 1001000, 10000000, 0, 0, NULL);
    HARUS(h.ulangan >= 9 && h.ulangan <= 11, "layar diam 10 detik: %d ulangan", h.ulangan);

    gerbang_mulai(&g, 60, 24, 1024 * 768); // encoder yang tidak pernah berhenti mengisi
    gerbang_datang(&g, 0);
    h = jalankan(&g, 0, 1000000, 0, 0, gemuk);
    HARUS(h.ulangan <= 24 + 1, "ulangan tanpa henti: %d", h.ulangan);
}

static int dasar264(int n) { static const int b[] = { 4144, 16628, 10544, 3367, 2427, 2368 }; return n < 6 ? b[n] : 2360 + n % 4; } // terukur di 1024x768

static void kedip(int baru, int ulangan, int (*awal)(int)) // tanda ketik yang berkedip: gambar baru yang nyaris kosong
{
    Gerbang g;
    int kirim = 0;
    gerbang_mulai(&g, 60, 24, 1024 * 768);
    gerbang_datang(&g, 0);
    gerbang_besar(&g, 60000, 1);
    jalankan(&g, 0, 2000000, 0, 0, awal);
    for (int64_t t = 2000000; t < 12000000; t += 530000) {
        HARUS(gerbang_datang(&g, t) == 1, "sesudah diam langsung lewat");
        kirim++;
        gerbang_besar(&g, baru, 1);
        for (int64_t s = t, w; (w = gerbang_tunggu(&g, s)) + s < t + 530000;) {
            s += w;
            gerbang_kirim(&g, s);
            gerbang_besar(&g, ulangan + kirim % 4, 0);
            kirim++;
        }
    }
    HARUS(kirim <= 45, "tanda ketik yang berkedip 10 detik: %d kiriman", kirim);
}

static void memperhalus_lagi(void) // encoder yang tiba-tiba mengirim banyak di layar yang diam tidak membuat perubahan berikutnya dikira kecil
{
    Gerbang g;
    gerbang_mulai(&g, 60, 24, 1024 * 768);
    gerbang_datang(&g, 0);
    gerbang_besar(&g, 60000, 1);
    jalankan(&g, 0, 2000000, 0, 0, NULL);
    gerbang_kirim(&g, 3000000), gerbang_besar(&g, 90000, 0);
    gerbang_datang(&g, 3100000), gerbang_besar(&g, 30000, 1);
    HARUS(g.ekor == 24, "perubahan 30 KB tidak ditajamkan: ekor %d", g.ekor);
}

static void kedip_selagi_menajamkan(void) // perubahan kecil tidak memotong penajaman gambar besar sebelumnya
{
    Gerbang g;
    int ulang = 0;
    gerbang_mulai(&g, 60, 24, 1024 * 768);
    gerbang_datang(&g, 0);
    gerbang_besar(&g, 60000, 1);
    jalankan(&g, 0, 2000000, 0, 0, dasar264);
    gerbang_datang(&g, 2000000); // gulir
    gerbang_besar(&g, 60000, 1);
    gerbang_kirim(&g, 2050000), gerbang_besar(&g, 30000, 0);
    HARUS(gerbang_datang(&g, 2060000) == 1, "tanda ketiknya");
    gerbang_besar(&g, 2500, 1);
    for (int64_t s = 2060000; ulang < 40 && g.ekor > 0; ulang++) {
        s += gerbang_tunggu(&g, s);
        gerbang_kirim(&g, s);
        gerbang_besar(&g, 25000, 0);
    }
    HARUS(ulang >= 22, "penajamannya terpotong: %d ulangan", ulang);
}

static void gambar_terakhir(void) // yang ditahan tetap terkirim walau sesudahnya layarnya diam
{
    Gerbang g;
    gerbang_mulai(&g, 30, 24, 1024 * 768);
    HARUS(gerbang_datang(&g, 1000000) == 1, "pertama");
    HARUS(gerbang_datang(&g, 1005000) == 0, "5 ms kemudian harus ditahan");
    HARUS(gerbang_datang(&g, 1010000) == 0, "10 ms kemudian harus ditahan");
    int64_t w = gerbang_tunggu(&g, 1010000);
    HARUS(w > 0 && w <= 1000000 / 30, "gilirannya %lld µs lagi", (long long)w);
    HARUS(gerbang_kirim(&g, 1010000 + w) == 1, "yang ditahan dikirim sebagai gambar baru");
    HARUS(!g.ditahan, "masih ditahan");
}

static void diminta(void)
{
    Gerbang g;
    gerbang_mulai(&g, 60, 24, 1024 * 768);
    gerbang_minta(&g, 0);
    HARUS(gerbang_tunggu(&g, 0) == GERBANG_KOSONG, "diminta sebelum ada gambar");
    gerbang_datang(&g, 0);
    gerbang_besar(&g, 50000, 1);
    jalankan(&g, 0, 3000000, 0, 0, NULL);
    HARUS(gerbang_tunggu(&g, 3000000) > 0, "layar diam");
    gerbang_minta(&g, 3000000);
    HARUS(gerbang_tunggu(&g, 3000000) == 0, "yang diminta tidak langsung dikirim");
    HARUS(gerbang_kirim(&g, 3000000) == 0, "yang diminta itu ulangan");
    gerbang_besar(&g, 60000, 0);
    Hasil h = jalankan(&g, 3000000, 900000, 0, 0, tajam10);
    HARUS(h.ulangan == 13, "gambar utuh harus ditajamkan lagi: %d ulangan", h.ulangan);
}

// Mode game: kursornya ikut digambar dan mouse melapor 1000 kali per detik selama 10 detik, di atas layar yang berubah hz kali per detik.
// Tiap kiriman menyibukkan perekam selama kerja; yang datang selama itu baru dilihatnya sesudahnya.
static void kursor(double hz, int fps, int kerja)
{
    Gerbang g;
    int64_t layar = 1000000, tahan = -1, pindah = -1, usang = 0, sibuk = 0;
    int n = 0, sampai = 0, kirim = 0, ada = 0;
    double jum = 0, maks = 0;

    gerbang_mulai(&g, fps, 24, 1024 * 768);
    for (int64_t t = 1000000; t < 11000000; t += 100) {
        int lewat = 0;
        if (hz ? t >= layar : !n) {
            n++;
            layar = 1000000 + (int64_t)(n * 1e6 / hz) + rand() % 800;
            if (tahan < 0)
                tahan = t;
            ada = 1;
        } else if (t % 1000 == 0 && pindah < 0) {
            pindah = t;
        }
        if (t < sibuk)
            continue;
        if (!gerbang_tunggu(&g, t))
            lewat = gerbang_kirim(&g, t);
        else if (ada)
            lewat = gerbang_datang(&g, t), ada = 0;
        else if (pindah >= 0)
            lewat = gerbang_geser(&g, t);
        if (!lewat)
            continue;
        kirim++;
        sibuk = t + kerja;
        gerbang_kerja(&g, kerja);
        gerbang_besar(&g, 5000, 1);
        if (pindah >= 0 && t - pindah > usang)
            usang = t - pindah;
        pindah = -1;
        if (tahan >= 0) {
            double d = (t - tahan) / 1000.0;
            if (n > 20) // iramanya sudah dikenal
                jum += d, sampai++, maks = d > maks ? d : maks;
            tahan = -1;
        }
    }
    if (getenv("CETAK"))
        printf("layar %3.0f Hz, FPS %3d, kerja %2d ms: gambar tertunda rata-rata %4.1f, terlama %4.1f ms; kursor paling lama %3.0f ms; %d kiriman per detik\n",
               hz, fps, kerja / 1000, sampai ? jum / sampai : 0, maks, usang / 1000.0, kirim / 10);
    if (hz && hz <= fps && kerja < 1e6 / hz)
        HARUS(maks <= 2.5, "layar %.0f Hz, %d fps, kerja %d: gambarnya tertunda rata-rata %.1f, terlama %.1f ms", hz, fps, kerja, jum / sampai, maks);
    if (!hz)
        HARUS(kirim >= 10 * (fps * 0.85) || kerja > 1000000 / fps, "layar diam, %d fps: kursornya hanya %d kali per detik", fps, kirim / 10);
    HARUS(usang <= (hz ? 1.6e6 / hz : 0) + g.jarak + kerja + 1000, "layar %.0f Hz, %d fps: kursornya tertinggal %lld µs", hz, fps, (long long)usang);
}

static void kursor_berhenti(void) // yang tertahan tetap terkirim sesudah mouse dan layarnya berhenti
{
    Gerbang g;
    int64_t t = 1000000, w;
    gerbang_mulai(&g, 60, 24, 1024 * 768);
    gerbang_kerja(&g, 5000);
    for (int i = 0; i < 30; i++)
        gerbang_datang(&g, t += 16667);
    HARUS(gerbang_geser(&g, t + 3000) == 0, "3 ms sesudah gambar harus menunggu gambar berikutnya");
    w = gerbang_tunggu(&g, t + 3000);
    HARUS(w > 15000 && w < 25000, "menunggu %lld µs", (long long)w);
    HARUS(gerbang_kirim(&g, t + 3000 + w) == 1, "kursor yang ditahan dikirim sebagai gambar baru");
    HARUS(!g.geser && gerbang_tunggu(&g, t + 3000 + w) == GERBANG_SUNYI, "sesudah itu layarnya diam");
    HARUS(gerbang_datang(&g, t + 3000 + w + 100) == 1, "gambar baru sesudah kursor langsung lewat");
}

static void ganti_fps(void)
{
    Gerbang g;
    gerbang_mulai(&g, 30, 24, 1024 * 768);
    jalankan(&g, 0, 1000000, 6944, 0, NULL);
    gerbang_fps(&g, 144);
    Hasil h = jalankan(&g, 1000000, 1000000, 6944, 0, NULL);
    HARUS(h.baru >= 140, "sesudah 30 -> 144 fps: %d", h.baru);
    gerbang_fps(&g, 30);
    h = jalankan(&g, 2000000, 1000000, 6944, 0, NULL);
    HARUS(h.baru >= 28 && h.baru <= 34, "sesudah 144 -> 30 fps: %d", h.baru);
}

int main(void)
{
    monitor_dan_fps();
    diam();
    kedip(300, 100, NULL);     // encoder kartu grafis
    kedip(2515, 2360, dasar264); // x264
    kedip_selagi_menajamkan();
    memperhalus_lagi();
    gambar_terakhir();
    diminta();
    static const double hz[] = { 0, 20, 24, 30, 32, 40, 45, 60, 75, 120, 144 };
    static const int fps[] = { 60, 144, 240 }, kerja[] = { 1000, 5000, 9000, 20000 };
    for (unsigned a = 0; a < sizeof hz / sizeof *hz; a++)
        for (unsigned b = 0; b < sizeof fps / sizeof *fps; b++)
            for (unsigned c = 0; c < sizeof kerja / sizeof *kerja; c++)
                kursor(hz[a], fps[b], kerja[c]);
    kursor_berhenti();
    ganti_fps();
    if (gagal)
        return printf("%d gagal\n", gagal), 1;
    puts("gerbang: semua lulus");
    return 0;
}
