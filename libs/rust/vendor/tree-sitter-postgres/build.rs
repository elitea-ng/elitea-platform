use std::fmt::Write as _;
use std::fs::File;
use std::io::{BufWriter, Read, Write};
use std::path::{Path, PathBuf};

const EXPECTED_PG_DECOMPRESSED_BYTES: usize = 56_532_219;
const EXPECTED_PG_DECOMPRESSED_SHA256: &str =
    "7c98c610435d8a1273efb03e793bfb880ca9f578aaafab3a4ea50ca50ee1a568";

struct Sha256 {
    state: [u32; 8],
    len_bits: u64,
    buf: [u8; 64],
    buf_len: usize,
}

impl Sha256 {
    const fn new() -> Self {
        Self {
            state: [
                0x6a09_e667, 0xbb67_ae85, 0x3c6e_f372, 0xa54f_f53a,
                0x510e_527f, 0x9b05_688c, 0x1f83_d9ab, 0x5be0_cd19,
            ],
            len_bits: 0,
            buf: [0u8; 64],
            buf_len: 0,
        }
    }

    fn update(&mut self, data: &[u8]) {
        self.len_bits = self.len_bits.wrapping_add((data.len() as u64) * 8);
        let mut i = 0;
        if self.buf_len > 0 {
            let take = (64 - self.buf_len).min(data.len());
            self.buf[self.buf_len..self.buf_len + take].copy_from_slice(&data[..take]);
            self.buf_len += take;
            i += take;
            if self.buf_len == 64 {
                let block = self.buf;
                self.compress(&block);
                self.buf_len = 0;
            }
        }
        while i + 64 <= data.len() {
            let block: [u8; 64] = data[i..i + 64].try_into().expect("64-byte block");
            self.compress(&block);
            i += 64;
        }
        if i < data.len() {
            let rem = data.len() - i;
            self.buf[..rem].copy_from_slice(&data[i..]);
            self.buf_len = rem;
        }
    }

    fn finish_hex(mut self) -> String {
        let len_bits = self.len_bits;
        self.update(&[0x80]);
        if self.buf_len > 56 {
            self.buf[self.buf_len..64].fill(0);
            let block = self.buf;
            self.compress(&block);
            self.buf_len = 0;
        }
        self.buf[self.buf_len..56].fill(0);
        self.buf[56..64].copy_from_slice(&len_bits.to_be_bytes());
        let block = self.buf;
        self.compress(&block);
        let mut hex = String::with_capacity(64);
        for word in self.state {
            let _ = write!(hex, "{word:08x}");
        }
        hex
    }

    fn compress(&mut self, block: &[u8; 64]) {
        const K: [u32; 64] = [
            0x428a_2f98, 0x7137_4491, 0xb5c0_fbcf, 0xe9b5_dba5, 0x3956_c25b, 0x59f1_11f1,
            0x923f_82a4, 0xab1c_5ed5, 0xd807_aa98, 0x1283_5b01, 0x2431_85be, 0x550c_7dc3,
            0x72be_5d74, 0x80de_b1fe, 0x9bdc_06a7, 0xc19b_f174, 0xe49b_69c1, 0xefbe_4786,
            0x0fc1_9dc6, 0x240c_a1cc, 0x2de9_2c6f, 0x4a74_84aa, 0x5cb0_a9dc, 0x76f9_88da,
            0x983e_5152, 0xa831_c66d, 0xb003_27c8, 0xbf59_7fc7, 0xc6e0_0bf3, 0xd5a7_9147,
            0x06ca_6351, 0x1429_2967, 0x27b7_0a85, 0x2e1b_2138, 0x4d2c_6dfc, 0x5338_0d13,
            0x650a_7354, 0x766a_0abb, 0x81c2_c92e, 0x9272_2c85, 0xa2bf_e8a1, 0xa81a_664b,
            0xc24b_8b70, 0xc76c_51a3, 0xd192_e819, 0xd699_0624, 0xf40e_3585, 0x106a_a070,
            0x19a4_c116, 0x1e37_6c08, 0x2748_774c, 0x34b0_bcb5, 0x391c_0cb3, 0x4ed8_aa4a,
            0x5b9c_ca4f, 0x682e_6ff3, 0x748f_82ee, 0x78a5_636f, 0x84c8_7814, 0x8cc7_0208,
            0x90be_fffa, 0xa450_6ceb, 0xbef9_a3f7, 0xc671_78f2,
        ];
        let mut w = [0u32; 64];
        for (i, chunk) in block.chunks_exact(4).enumerate() {
            w[i] = u32::from_be_bytes(chunk.try_into().expect("4 bytes"));
        }
        for i in 16..64 {
            let s0 = w[i - 15].rotate_right(7) ^ w[i - 15].rotate_right(18) ^ (w[i - 15] >> 3);
            let s1 = w[i - 2].rotate_right(17) ^ w[i - 2].rotate_right(19) ^ (w[i - 2] >> 10);
            w[i] = w[i - 16]
                .wrapping_add(s0)
                .wrapping_add(w[i - 7])
                .wrapping_add(s1);
        }
        let [mut a, mut b, mut c, mut d, mut e, mut f, mut g, mut h] = self.state;
        for i in 0..64 {
            let s1 = e.rotate_right(6) ^ e.rotate_right(11) ^ e.rotate_right(25);
            let ch = (e & f) ^ ((!e) & g);
            let temp1 = h
                .wrapping_add(s1)
                .wrapping_add(ch)
                .wrapping_add(K[i])
                .wrapping_add(w[i]);
            let s0 = a.rotate_right(2) ^ a.rotate_right(13) ^ a.rotate_right(22);
            let maj = (a & b) ^ (a & c) ^ (b & c);
            let temp2 = s0.wrapping_add(maj);
            h = g;
            g = f;
            f = e;
            e = d.wrapping_add(temp1);
            d = c;
            c = b;
            b = a;
            a = temp1.wrapping_add(temp2);
        }
        let delta = [a, b, c, d, e, f, g, h];
        for (dst, add) in self.state.iter_mut().zip(delta) {
            *dst = dst.wrapping_add(add);
        }
    }
}

fn decompress_parser(
    gz_path: &str,
    out_name: &str,
    expected_bytes: usize,
    expected_sha256: &str,
) -> PathBuf {
    println!("cargo:rerun-if-changed={gz_path}");
    let out_dir = PathBuf::from(std::env::var_os("OUT_DIR").expect("OUT_DIR set by Cargo"));
    let out_path = out_dir.join(out_name);
    let gz_file = File::open(gz_path).expect("open parser.c.gz");
    let mut decoder = flate2::read::GzDecoder::new(gz_file);
    let out_file = File::create(&out_path).expect("create decompressed parser.c");
    let mut writer = BufWriter::new(out_file);
    let mut hasher = Sha256::new();
    let mut buf = [0u8; 64 * 1024];
    let mut total = 0usize;
    loop {
        let n = decoder.read(&mut buf).expect("read gzip stream");
        if n == 0 {
            break;
        }
        hasher.update(&buf[..n]);
        writer.write_all(&buf[..n]).expect("write parser.c");
        total += n;
    }
    writer.flush().expect("flush parser.c");
    assert_eq!(
        total, expected_bytes,
        "{gz_path} decompressed to {total} bytes, expected {expected_bytes}"
    );
    let actual_sha256 = hasher.finish_hex();
    assert_eq!(
        actual_sha256, expected_sha256,
        "{gz_path} decompressed SHA-256 mismatch"
    );
    out_path
}

fn main() {
    let pg_src = Path::new("postgres/src");
    let plpgsql_enabled = std::env::var_os("CARGO_FEATURE_PLPGSQL").is_some();

    let mut c_config = cc::Build::new();
    c_config.std("c11").include(pg_src).warnings(false);

    if std::env::var("CARGO_CFG_TARGET_ENV").as_deref() == Ok("msvc") {
        c_config.flag("-utf-8");
    }

    let pg_parser = decompress_parser(
        "postgres/src/parser.c.gz",
        "pg_parser.c",
        EXPECTED_PG_DECOMPRESSED_BYTES,
        EXPECTED_PG_DECOMPRESSED_SHA256,
    );
    c_config.file(&pg_parser);

    let pg_scanner = pg_src.join("scanner.c");
    c_config.file(&pg_scanner);
    println!("cargo:rerun-if-changed={}", pg_scanner.display());

    if plpgsql_enabled {
        let plpgsql_src = Path::new("plpgsql/src");
        c_config.include(plpgsql_src);

        let plpgsql_parser = plpgsql_src.join("parser.c");
        c_config.file(&plpgsql_parser);
        println!("cargo:rerun-if-changed={}", plpgsql_parser.display());

        let plpgsql_scanner = plpgsql_src.join("scanner.c");
        c_config.file(&plpgsql_scanner);
        println!("cargo:rerun-if-changed={}", plpgsql_scanner.display());
    }

    c_config.compile("tree-sitter-postgres");
}
