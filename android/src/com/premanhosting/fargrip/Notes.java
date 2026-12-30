package com.premanhosting.fargrip;

import java.text.SimpleDateFormat;
import java.util.ArrayDeque;
import java.util.Date;
import java.util.Locale;

/** Catatan aplikasi, hanya di memori: ikut ke "Lapor bug / saran" bila penggunanya mau. Tanpa isi halaman, password, atau ID PC. */
final class Notes {
    private static final int MAX = 300;
    private static final ArrayDeque<String> LINES = new ArrayDeque<>();

    private Notes() { }

    static synchronized void add(String s) {
        if (LINES.size() >= MAX) LINES.removeFirst();
        if (s.length() > 400) s = s.substring(0, 400) + "…";
        LINES.addLast(new SimpleDateFormat("yyyy/MM/dd HH:mm:ss", Locale.US).format(new Date()) + " " + s.replace('\n', ' '));
    }

    static synchronized String text() {
        StringBuilder b = new StringBuilder();
        for (String l : LINES) b.append(l).append('\n');
        return b.toString();
    }
}
