---
date: 2026-12-30
---
## The vector service is steadier under load

Indexing and search use less memory in the vector service. A lost vector pod is noticed in about 15 seconds, and the next call uses a new connection. A callback token that was minted for a person is checked again after 5 seconds at most, so a withdrawn right stops working sooner. The text of each chunk is copied once, a message to the vector service may be 16 MiB at most (the worker and the engines already stay below it), and at most 8 upsert batches are worked on at once in each replica (chart values `vector.limits.maxMessageBytes` and `vector.limits.maxParallelUpserts`). A batch that waits too long for its turn is sent again by the client a few times, so a busy replica slows an index run down and does not fail it. A search that applies no score cut-off no longer reads the stored vectors of its results from the database.
