package host

// termSize menjepit ukuran terminal dari pengontrol: kolom 20..500, baris 5..300 (pseudo console memakai int16, dan
// ukuran yang aneh tidak boleh membuat host crash).
func termSize(cols, rows int) (int, int) {
	return min(max(cols, 20), 500), min(max(rows, 5), 300)
}
