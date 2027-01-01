// Yang dipakai bersama oleh perekam.c dan ddagrab.patch: ddagrab menangkap layarnya, perekam.c mengodekan dan mengirimnya.
#ifndef FARGRIP_PEREKAM_H
#define FARGRIP_PEREKAM_H

#include <stdatomic.h>
#include <stdint.h>

#include "gerbang.h"

typedef struct Perekam {
    // dari perekam.c, boleh diganti kapan saja dari thread mana pun
    atomic_int kursor; // gambar juga kursornya
    atomic_int minta;  // kirim sesuatu sekarang
    atomic_int henti;

    int fps;           // gambar baru per detik, paling banyak; tetap selama jalan
    int ekor;          // Gerbang.ekor_penuh

    // dari ddagrab, tentang gambar yang baru saja diserahkannya. Waktunya QueryPerformanceCounter.
    int baru;          // gambar baru, bukan ulangan
    int64_t tampil;    // kapan Windows selesai menggambarnya
    int64_t ambil;     // kapan ia diambil
    int64_t lepas;     // kapan gerbangnya melepaskannya ke encoder

    Gerbang gerbang;   // hanya thread yang menjalankan filter graph-nya
} Perekam;

extern Perekam ff_perekam; // di vsrc_ddagrab.c

#endif
