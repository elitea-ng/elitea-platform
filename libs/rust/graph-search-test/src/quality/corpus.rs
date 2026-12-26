//! The documents of a run and their chunks.
//!
//! `prepare.mjs` writes the documents of a scope into `docs.jsonl`. They are
//! cut by `elitea-doc-chunk` with the product's default settings: the
//! `universal` chunker picks the markdown chunker for `.md` and `.mdx`
//! (headers H1 to H4, pieces under 100 characters merged, 512 tokens with an
//! overlap of 10) and the text chunker for a passage of the benchmark.

use std::collections::BTreeMap;
use std::path::Path;

use elitea_doc_chunk::{ChunkingConfig, chunk};
use serde::Deserialize;
use serde_json::json;

use super::Res;
use super::tokens;

/// One line of `docs.jsonl`.
#[derive(Clone, Debug, Deserialize)]
pub struct Doc {
    /// The path of a platform document, or `musique:<passage id>`.
    pub id: String,
    /// What the model is told the document is called.
    pub title: String,
    /// The text.
    pub text: String,
    /// `docs` or `musique`: the namespace of its index.
    pub space: String,
    /// The extension the chunker is picked by.
    pub ext: String,
}

/// A chunk of a document.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ChunkRec {
    /// `<document>#<n>`, n from 1.
    pub id: String,
    /// The document.
    pub document: String,
    /// The document's title.
    pub title: String,
    /// The namespace.
    pub space: String,
    /// The text.
    pub text: String,
    /// Its tokens (cl100k).
    pub tokens: usize,
}

/// Reads `docs.jsonl`.
///
/// # Errors
/// A message when the file cannot be read or a line does not parse.
pub fn read_docs(path: &Path) -> Res<Vec<Doc>> {
    let text = std::fs::read_to_string(path).map_err(|e| format!("{}: {e}", path.display()))?;
    text.lines()
        .filter(|line| !line.trim().is_empty())
        .enumerate()
        .map(|(i, line)| {
            serde_json::from_str::<Doc>(line)
                .map_err(|e| format!("{} line {}: {e}", path.display(), i + 1))
        })
        .collect()
}

/// The chunks of every document, in document order.
///
/// # Errors
/// A message when a document cannot be chunked.
pub fn chunk_docs(docs: &[Doc]) -> Res<Vec<ChunkRec>> {
    let config = ChunkingConfig::default();
    let mut out = Vec::new();
    for doc in docs {
        let source = if doc.id.ends_with(&doc.ext) {
            doc.id.clone()
        } else {
            format!("{}{}", doc.id, doc.ext)
        };
        let chunks = chunk(&doc.text, &source, &config)
            .map_err(|e| format!("{}: cannot chunk: {e:?}", doc.id))?;
        for piece in chunks {
            if piece.text.trim().is_empty() {
                continue;
            }
            out.push(ChunkRec {
                id: format!("{}#{}", doc.id, piece.chunk_id),
                document: doc.id.clone(),
                title: doc.title.clone(),
                space: doc.space.clone(),
                tokens: tokens::count(&piece.text),
                text: piece.text,
            });
        }
    }
    Ok(out)
}

/// What the corpus holds, as JSON: documents, chunks and tokens, in all and
/// by namespace, and the largest chunk.
#[must_use]
pub fn describe(docs: &[Doc], chunks: &[ChunkRec]) -> serde_json::Value {
    let mut by_space: BTreeMap<&str, (usize, usize, usize)> = BTreeMap::new();
    for doc in docs {
        by_space.entry(doc.space.as_str()).or_default().0 += 1;
    }
    for piece in chunks {
        let slot = by_space.entry(piece.space.as_str()).or_default();
        slot.1 += 1;
        slot.2 += piece.tokens;
    }
    let spaces: serde_json::Map<String, serde_json::Value> = by_space
        .into_iter()
        .map(|(space, (d, c, t))| {
            (
                space.to_owned(),
                json!({"documents": d, "chunks": c, "tokens": t}),
            )
        })
        .collect();
    json!({
        "documents": docs.len(),
        "chunks": chunks.len(),
        "tokens": chunks.iter().map(|c| c.tokens).sum::<usize>(),
        "largest_chunk_tokens": chunks.iter().map(|c| c.tokens).max().unwrap_or(0),
        "by_space": spaces,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn doc(id: &str, ext: &str, text: &str) -> Doc {
        Doc {
            id: id.to_owned(),
            title: id.to_owned(),
            text: text.to_owned(),
            space: "docs".to_owned(),
            ext: ext.to_owned(),
        }
    }

    #[test]
    fn a_markdown_document_gives_numbered_chunks() {
        let text = "# One\n\nFirst section text that is long enough to stand by itself as a chunk of the document.\n\n# Two\n\nSecond section text that is also long enough to stand by itself as a chunk here.\n";
        let chunks = chunk_docs(&[doc("a/b.md", ".md", text)]).expect("chunks");
        assert!(!chunks.is_empty());
        assert!(chunks[0].id.starts_with("a/b.md#"));
        assert!(
            chunks
                .iter()
                .all(|c| c.document == "a/b.md" && c.tokens > 0)
        );
    }

    #[test]
    fn a_passage_is_one_chunk() {
        let passage = doc(
            "musique:mq-1",
            ".txt",
            "Video games are playable on various versions of iPods.",
        );
        let chunks = chunk_docs(&[passage]).expect("chunks");
        assert_eq!(chunks.len(), 1);
        assert_eq!(chunks[0].id, "musique:mq-1#1");
    }

    #[test]
    fn the_description_counts_what_is_there() {
        let docs = vec![doc(
            "a.md",
            ".md",
            "# T\n\nSome text of a document that is long enough to be a chunk of its own.\n",
        )];
        let chunks = chunk_docs(&docs).expect("chunks");
        let d = describe(&docs, &chunks);
        assert_eq!(d["documents"], 1);
        assert_eq!(d["chunks"], chunks.len());
    }
}
