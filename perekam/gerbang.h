// Kapan sebuah gambar dikirim. Hitungan murni tanpa Windows, supaya bisa dites di Linux (uji-gerbang.c). Waktunya mikrodetik.
//
//   - Gambar baru dikirim saat itu juga, paling sering sekian fps. Yang datang terlalu cepat ditahan: digantikan gambar berikutnya, atau
//     dikirim begitu gilirannya tiba, jadi gambar terakhir sebuah gerakan tidak pernah tertinggal.
//   - Sesudah layarnya diam gambarnya dikirim ulang beberapa kali, supaya encoder sempat menajamkannya (gambar yang bergerak dibatasi
//     jatah bitrate-nya). Berhenti begitu ulangannya nyaris kosong: tidak ada lagi yang bisa ditajamkan. Gambar baru yang sendirinya nyaris
//     kosong, mis. tanda ketik yang berkedip, tidak butuh ditajamkan.
//   - Sesudah itu satu ulangan per detik, supaya penerimanya tahu sambungannya masih hidup.
//   - Kursor yang ikut digambar (mode game) menumpang gambar berikutnya selagi layarnya sendiri terus berubah. Dikirim sendiri hanya di layar
//     yang diam, atau di sela dua gambar bila sempat selesai sebelum yang berikutnya datang: mouse melapor 1000 kali per detik, dan gambar
//     game yang harus menunggu kursornya selesai dikodekan tertunda separuh jaraknya.
#ifndef FARGRIP_GERBANG_H
#define FARGRIP_GERBANG_H

#include <stdint.h>

#define GERBANG_KOSONG INT64_MAX
#define GERBANG_SUNYI  50000   // selama ini tanpa gambar baru = layarnya diam
#define GERBANG_RAPAT  16667   // jarak ulangan yang menajamkan
#define GERBANG_KECIL  2000    // byte: kiriman sekecil ini tidak menambah apa-apa
#define GERBANG_TENANG 3       // sekian ulangan yang nyaris kosong berturut-turut: sudah tajam
#define GERBANG_DIAM   1000000 // jarak ulangan di layar yang diam
#define GERBANG_IRAMA  100000  // layar yang berubah lebih jarang dari ini tidak punya irama yang patut ditunggu

typedef struct Gerbang {
    int64_t jarak;   // jarak terpendek antara dua gambar baru
    int64_t boleh;   // gambar baru berikutnya boleh lewat sejak ini
    int64_t ulang;   // kapan gambar terakhir dikirim ulang; GERBANG_KOSONG = belum ada gambar
    int64_t kirim;   // terakhir kali mengirim
    int64_t layar;   // terakhir kali layarnya berubah, tidak termasuk kursornya
    int64_t irama;   // jarak rata-rata antara dua perubahan itu; 0 = layarnya diam
    int64_t kerja;   // lama rata-rata mengerjakan satu gambar
    int ekor_penuh;  // ulangan yang menajamkan, paling banyak
    int ditahan;     // ada gambar baru yang belum dikirim
    int geser;       // kursornya sudah pindah, dan itu belum dikirim
    int ekor;        // sisa ulangan yang menajamkan
    int sisa;        // ekor waktu gambar baru terakhir datang: punya perubahan sebelumnya
    int tenang;      // ulangan berturut-turut yang nyaris kosong
    int dasar;       // ulangan terakhir sesudah ekornya habis, byte: sebesar inilah layar yang sama sekali tidak berubah; 0 = belum tahu
    int dasar_maks;  // lebih besar dari ini pasti belum tajam: encoder kadang memperhalus lagi sesudah lama diam
} Gerbang;

// Sedikit di atas pilihannya: monitor "60 Hz" yang sebenarnya 60,5 tidak boleh kehilangan satu gambar tiap dua detik.
static inline void gerbang_fps(Gerbang *g, int fps)
{
    g->jarak = (int64_t)(1000000 / (fps * 1.03 + 1));
}

static inline void gerbang_mulai(Gerbang *g, int fps, int ekor, int piksel)
{
    *g = (Gerbang){ .ulang = GERBANG_KOSONG, .ekor_penuh = ekor, .dasar_maks = piksel / 150 };
    gerbang_fps(g, fps);
}

static inline void gerbang_baru(Gerbang *g, int64_t t)
{
    int64_t sunyi = g->jarak * 5 / 2;
    g->ditahan = g->geser = g->tenang = 0;
    g->sisa = g->ekor;
    g->ekor = g->ekor_penuh;
    g->kirim = t;
    g->ulang = t + (sunyi > GERBANG_SUNYI ? sunyi : GERBANG_SUNYI);
}

static inline void gerbang_lewat(Gerbang *g, int64_t t)
{
    g->boleh = t - g->boleh > g->jarak ? t + g->jarak : g->boleh + g->jarak;
    gerbang_baru(g, t);
}

// Gambar baru datang. 1 = kirim sekarang, 0 = ditahan. Yang datang sedikit lebih awal dari gilirannya tetap lewat: jarak antargambar
// monitor tidak pernah persis sama.
static inline int gerbang_datang(Gerbang *g, int64_t t)
{
    int64_t jeda = t - g->layar;
    g->irama = jeda > GERBANG_IRAMA ? 0 : g->irama ? g->irama + (jeda - g->irama) / 8 : jeda;
    g->layar = t;
    if (t + g->jarak / 4 >= g->boleh) {
        gerbang_lewat(g, t);
        return 1;
    }
    g->ditahan = 1;
    return 0;
}

// Paling cepat kapan kursor yang pindah boleh dikirim sendiri, dilihat dari waktu t.
static inline int64_t gerbang_giliran_kursor(const Gerbang *g, int64_t t)
{
    int64_t a = g->kirim + g->jarak, nanti = g->layar + g->irama * 3 / 2; // sampai selama itu gambar berikutnya masih ditunggu
    if (a < t)
        a = t;
    if (g->irama && a < nanti && a + g->kerja * 5 / 4 + 2000 > g->layar + g->irama)
        a = nanti;
    return a;
}

// Lama mengerjakan gambar yang baru saja selesai.
static inline void gerbang_kerja(Gerbang *g, int64_t lama)
{
    g->kerja = g->kerja ? g->kerja + (lama - g->kerja) / 8 : lama;
}

// Hanya kursornya yang pindah. 1 = kirim sekarang.
static inline int gerbang_geser(Gerbang *g, int64_t t)
{
    g->geser = 1;
    if (g->ditahan || t < gerbang_giliran_kursor(g, t))
        return 0;
    gerbang_baru(g, t);
    return 1;
}

// Berapa lama lagi sesuatu harus dikirim walau tidak ada gambar baru; 0 = sekarang.
static inline int64_t gerbang_tunggu(const Gerbang *g, int64_t t)
{
    int64_t kapan = g->ditahan ? g->boleh : g->ulang;
    if (kapan == GERBANG_KOSONG)
        return GERBANG_KOSONG;
    if (g->geser && !g->ditahan && gerbang_giliran_kursor(g, t) < kapan)
        kapan = gerbang_giliran_kursor(g, t);
    return kapan > t ? kapan - t : 0;
}

// Waktunya tiba (gerbang_tunggu = 0). 1 = yang dikirim gambar baru atau kursor yang tadi ditahan, 0 = ulangan.
static inline int gerbang_kirim(Gerbang *g, int64_t t)
{
    if (g->ditahan) {
        gerbang_lewat(g, t);
        return 1;
    }
    if (g->geser && t >= gerbang_giliran_kursor(g, t)) {
        gerbang_baru(g, t);
        return 1;
    }
    g->kirim = t;
    if (g->ekor > 0) {
        g->ekor--;
        g->ulang = t + (g->jarak > GERBANG_RAPAT ? g->jarak : GERBANG_RAPAT);
    } else {
        g->ulang = t + GERBANG_DIAM;
    }
    return 0;
}

// Besar kiriman terakhir sesudah dikodekan; baru = bukan ulangan. Layar yang sama persis pun tidak selalu kosong (x264 di 1080p beberapa
// KB tiap gambar), jadi besarnya dipelajari dari ulangan di layar yang sudah tajam dan diam.
static inline void gerbang_besar(Gerbang *g, int byte, int baru)
{
    if (!baru && !g->ekor)
        g->dasar = byte < g->dasar_maks ? byte : g->dasar_maks;
    if (byte >= GERBANG_KECIL && byte > g->dasar + g->dasar / 4) {
        g->tenang = 0;
    } else if (baru) {
        g->ekor = g->sisa; // penajaman perubahan sebelumnya tetap diteruskan
    } else if (++g->tenang >= GERBANG_TENANG && g->ekor > 0) {
        g->ekor = 0;
        g->ulang = g->kirim + GERBANG_DIAM;
    }
}

// Ada yang meminta gambar utuh (penonton baru, atau paket yang hilang): dikirim sekarang, lalu ditajamkan lagi.
static inline void gerbang_minta(Gerbang *g, int64_t t)
{
    if (g->ulang == GERBANG_KOSONG)
        return;
    g->ulang = t;
    g->ekor = g->ekor_penuh;
    g->tenang = 0;
}

#endif
