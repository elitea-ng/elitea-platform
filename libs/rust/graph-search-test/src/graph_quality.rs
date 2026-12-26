//! `graph-quality`: the quality run of the graph search test (ADR-0055
//! Amendment 2, Q0.5). It calls the owner's chat and embedding models and
//! writes to a test collection at the address it is given.
//!
//! ```text
//! graph-quality corpus  --docs docs.jsonl
//! graph-quality extract --docs F --settings F --cache DIR --out DIR
//! graph-quality run     --docs F --questions F --settings F --cache DIR --out DIR
//!                       --qdrant-url URL --collection graphtest_NAME --split tune|final|all
//!                       [--ids a,b] [--no-answers] [--reload] [--allow-extraction] [--revision COMMIT]
//! graph-quality drop    --qdrant-url URL --collection graphtest_NAME
//! ```
//!
//! `tools/graph-search-test/quality/run.sh` runs these in a container.

use std::process::ExitCode;

use elitea_graph_search_test::quality::Res;
use elitea_graph_search_test::quality::args::Args;
use elitea_graph_search_test::quality::flow;

async fn dispatch() -> Res<()> {
    let words: Vec<String> = std::env::args().skip(1).collect();
    let (command, rest) = words
        .split_first()
        .ok_or_else(|| "a command is required: corpus, extract, run or drop".to_owned())?;
    let args = Args::parse(rest)?;
    match command.as_str() {
        "corpus" => flow::corpus(&args),
        "extract" => flow::extract(&args).await,
        "run" => flow::run_questions(&args).await,
        "drop" => flow::drop_collection(&args).await,
        other => Err(format!("unknown command {other}")),
    }
}

#[tokio::main]
async fn main() -> ExitCode {
    match dispatch().await {
        Ok(()) => ExitCode::SUCCESS,
        Err(message) => {
            eprintln!("error: {message}");
            ExitCode::FAILURE
        }
    }
}
