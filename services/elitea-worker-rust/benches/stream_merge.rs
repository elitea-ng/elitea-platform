//! #4899: the cost of folding a turn's text deltas, before and after.
//!
//! `cargo bench --locked --features stream-merge-bench --bench stream_merge`
//! folds 10,000 deltas of 20 bytes through the merge that copied the whole
//! text so far per delta (the reference) and through the in-place merge, and
//! prints the time, the buffers allocated and their bytes. It fails when the
//! texts differ or the in-place merge costs more than the reference. The
//! counts come from the accumulating buffer (this crate forbids unsafe code,
//! so no counting allocator); the time is wall-clock. Without `--bench` (for
//! example `cargo test --all-targets`) it runs a short turn once as a smoke
//! check.

use std::process::exit;
use std::time::Instant;

use elitea_worker_rust::agents::stream_merge_bench::{TurnCost, run_in_place, run_reference};

fn timed(run: fn(&[String]) -> TurnCost, deltas: &[String]) -> (TurnCost, f64) {
    let started = Instant::now();
    let cost = run(deltas);
    (cost, started.elapsed().as_secs_f64() * 1e6)
}

fn main() {
    let bench_mode = std::env::args().any(|argument| argument == "--bench");
    let count = if bench_mode { 10_000 } else { 200 };
    let deltas: Vec<String> = (0..count).map(|index| format!("{index:020}")).collect();
    let (old, old_us) = timed(run_reference, &deltas);
    let (new, new_us) = timed(run_in_place, &deltas);
    println!("deltas: {count} of 20 bytes");
    println!(
        "reference: {old_us:.0} us, {} allocations, {} bytes",
        old.allocations, old.bytes
    );
    println!(
        "in place:  {new_us:.0} us, {} allocations, {} bytes",
        new.allocations, new.bytes
    );
    if old.text != new.text || old.streamed != new.streamed {
        eprintln!("stream_merge: the texts differ");
        exit(1);
    }
    if new.allocations > old.allocations || new.bytes > old.bytes {
        eprintln!("stream_merge: the in-place merge costs more than the reference");
        exit(1);
    }
}
