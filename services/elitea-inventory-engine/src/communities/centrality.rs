//! The undirected weighted multigraph `_nx_to_igraph` builds, and the igraph
//! measures `_build_community_data` takes over it: `PageRank`, betweenness,
//! strength and modularity.
//!
//! Every measure is computed on the WHOLE graph, once (Python's "pre-compute
//! global centrality arrays once"); a community's centroids read their
//! members' entries. Betweenness is exact in every connected component of
//! up to [`BETWEENNESS_PIVOTS`] vertices and estimated from that many
//! sources in a larger one (#3980): exact Brandes grows as `V·E` and took
//! over an hour on a 54k-entity graph.
//!
//! igraph semantics kept, because they change the numbers:
//!
//! * the graph is a **multigraph**: `as_undirected(mode="each")` keeps one
//!   undirected edge per directed edge, so `a → b` plus `b → a` is two
//!   parallel edges. Strength and `PageRank` see their summed weight;
//!   betweenness counts a shortest path once per parallel edge it can take
//!   (networkx, which collapses parallel edges, gives different numbers);
//! * a self-loop counts twice in a vertex's strength and in `PageRank`'s
//!   transition weights, once in a community's internal weight;
//! * betweenness reads `1 / weight` as the edge length, compares path
//!   lengths with igraph's relative epsilon (1e-10) and halves the result
//!   (undirected, each pair once);
//! * `PageRank` is igraph's default (PRPACK): damping 0.85, transitions
//!   proportional to edge weight, a vertex without edges spreads its rank
//!   evenly over all vertices. PRPACK solves the system directly; here it is
//!   iterated to 1e-15, which agrees to better than 1e-12.
//!
//! WHY NOT A GRAPH CRATE. Checked against the igraph goldens (2026-10-08):
//! `rustworkx-core` 0.18 has no `PageRank` and only unweighted betweenness;
//! `petgraph` 0.8's `page_rank` is unweighted; `graphrs` 0.12 collapses
//! parallel edges in betweenness (networkx's numbers: `s` = 3.5, not
//! igraph's 10/3) and its weighted `PageRank` on an undirected multigraph
//! returns 1/42 for every vertex. None reproduces the measures Python ran.

use std::cmp::Ordering;
use std::collections::BinaryHeap;

/// `PageRank`'s damping factor (igraph's default).
const DAMPING: f64 = 0.85;
/// The power iteration stops once an iteration moves the vector less than
/// this (L1).
const PAGERANK_TOLERANCE: f64 = 1e-15;
/// …or after this many iterations.
const PAGERANK_MAX_ITERATIONS: usize = 10_000;
/// igraph's `IGRAPH_SHORTEST_PATH_EPSILON`: two path lengths this close
/// (relatively) are equal.
const PATH_EPSILON: f64 = 1e-10;

/// Shortest-path sources per connected component above which betweenness
/// is estimated rather than exact ([`Undirected::betweenness_from`]).
pub(crate) const BETWEENNESS_PIVOTS: usize = 256;

/// Betweenness scores, and the work spent on them.
#[derive(Debug, Clone, PartialEq)]
pub(crate) struct Betweenness {
    /// By vertex.
    pub(crate) scores: Vec<f64>,
    /// Shortest-path sources walked.
    pub(crate) sources: usize,
    /// Heap pops plus incidence entries scanned: the work, which a test
    /// bounds ([`BETWEENNESS_PIVOTS`] `· (V + 2E)` and change).
    pub(crate) steps: u64,
}

/// An undirected weighted multigraph on vertices `0..vertices`.
#[derive(Debug, Clone, Default, PartialEq)]
pub(crate) struct Undirected {
    pub(crate) vertices: usize,
    /// `(u, v, weight)`, one per directed edge of the source graph, in
    /// its edge order; `u == v` is a self-loop.
    pub(crate) edges: Vec<(usize, usize, f64)>,
}

impl Undirected {
    /// Per vertex, its incident edges `(other end, weight)`; a self-loop
    /// is listed twice, as igraph's incidence lists list it.
    fn adjacency(&self) -> Vec<Vec<(usize, f64)>> {
        let mut adjacency = vec![Vec::new(); self.vertices];
        for &(u, v, weight) in &self.edges {
            adjacency[u].push((v, weight));
            adjacency[v].push((u, weight));
        }
        adjacency
    }

    /// `Graph.strength(weights="weight")`: the summed weight of a vertex's
    /// edges, a self-loop twice.
    pub(crate) fn strength(&self) -> Vec<f64> {
        let mut strength = vec![0.0; self.vertices];
        for &(u, v, weight) in &self.edges {
            strength[u] += weight;
            strength[v] += weight;
        }
        strength
    }

    /// `Graph.pagerank(weights="weight")`.
    #[allow(clippy::cast_precision_loss, reason = "a vertex count")]
    pub(crate) fn pagerank(&self) -> Vec<f64> {
        let n = self.vertices;
        if n == 0 {
            return Vec::new();
        }
        let adjacency = self.adjacency();
        let strength = self.strength();
        let uniform = 1.0 / n as f64;
        let mut rank = vec![uniform; n];
        for _ in 0..PAGERANK_MAX_ITERATIONS {
            let dangling: f64 = (0..n)
                .filter(|&vertex| strength[vertex] <= 0.0)
                .map(|vertex| rank[vertex])
                .sum();
            let base = (1.0 - DAMPING) * uniform + DAMPING * dangling * uniform;
            let mut next = vec![base; n];
            for (vertex, edges) in adjacency.iter().enumerate() {
                if strength[vertex] <= 0.0 {
                    continue;
                }
                let share = DAMPING * rank[vertex] / strength[vertex];
                for &(other, weight) in edges {
                    next[other] += share * weight;
                }
            }
            let total: f64 = next.iter().sum();
            if total > 0.0 {
                for value in &mut next {
                    *value /= total;
                }
            }
            let change: f64 = next.iter().zip(&rank).map(|(a, b)| (a - b).abs()).sum();
            rank = next;
            if change < PAGERANK_TOLERANCE {
                break;
            }
        }
        rank
    }

    /// `Graph.betweenness(weights=[1 / w for each edge])` (Brandes over
    /// Dijkstra), with a non-positive weight read as length 1 as Python
    /// does; estimated from [`BETWEENNESS_PIVOTS`] sources in a connected
    /// component larger than that, chosen by `keys` ([`Self::betweenness_from`]).
    pub(crate) fn betweenness(&self, keys: &[u64]) -> Vec<f64> {
        self.betweenness_from(BETWEENNESS_PIVOTS, Some(keys)).scores
    }

    /// Betweenness with at most `pivots` shortest-path sources per
    /// connected component (#3980).
    ///
    /// A component of `pivots` vertices or fewer is computed exactly, every
    /// vertex a source, in vertex order: the numbers are igraph's, to the
    /// bit (each vertex sums the same contributions in the same order as a
    /// pass over every source would). A larger component takes `pivots`
    /// sources and scales their sum by `size / pivots`: Brandes and Pich's
    /// estimator, unbiased for the exact value. The sources are the
    /// component's vertices with the lowest `keys` (a stable hash of each
    /// entity id, [`id_key`]): a run that adds entities keeps most of the
    /// sources it had, so untouched communities keep their centroids and
    /// their labels can be reused. Without keys (tests), they are spread
    /// evenly in vertex order. The scale is the same for every vertex of a
    /// component, and a community's scores are compared min-max within it,
    /// so the scale itself never moves a centroid. Exact Brandes is `O(V·E log V)`: on a 54k-entity graph
    /// it ran for over an hour and grew with every source added, while
    /// betweenness is only a fifth of a centroid's score, compared within
    /// its community. Here the work is at most `pivots · (V + 2E)` heap
    /// steps: linear in the graph.
    ///
    /// Each source resets only the vertices it reached, not every vertex
    /// of the graph (the `O(V²)` floor of the plain loop).
    pub(crate) fn betweenness_from(&self, pivots: usize, keys: Option<&[u64]>) -> Betweenness {
        let n = self.vertices;
        let mut adjacency: Vec<Vec<(usize, f64)>> = vec![Vec::new(); n];
        for &(u, v, weight) in &self.edges {
            if u == v {
                // A self-loop is never on a shortest path.
                continue;
            }
            let length = if weight > 0.0 { 1.0 / weight } else { 1.0 };
            adjacency[u].push((v, length));
            adjacency[v].push((u, length));
        }
        let mut walk = Walk::new(n);
        let mut score = vec![0.0; n];
        let mut sources = 0_usize;
        for component in components(&adjacency) {
            let (chosen, scale) = choose(component, pivots, keys);
            for source in chosen {
                sources += 1;
                walk.pass(source, scale, &adjacency, &mut score);
            }
        }
        for value in &mut score {
            *value /= 2.0;
        }
        Betweenness {
            scores: score,
            sources,
            steps: walk.steps,
        }
    }

    /// `Graph.modularity(membership, weights="weight", resolution=γ)`:
    /// `Σ_c (e_c − γ k_c² / 2m) / 2m`, `e_c` twice the weight inside `c`
    /// and `k_c` its summed strength. `NaN` without edge weight, as igraph.
    pub(crate) fn modularity(&self, membership: &[usize], resolution: f64) -> f64 {
        let communities = membership.iter().max().map_or(0, |last| last + 1);
        let mut inside = vec![0.0; communities];
        let mut strength = vec![0.0; communities];
        let mut total = 0.0;
        for &(u, v, weight) in &self.edges {
            let (a, b) = (membership[u], membership[v]);
            if a == b {
                inside[a] += 2.0 * weight;
            }
            strength[a] += weight;
            strength[b] += weight;
            total += weight;
        }
        if total <= 0.0 {
            return f64::NAN;
        }
        let mut modularity = 0.0;
        for (e, k) in inside.iter().zip(&strength) {
            modularity += e;
            modularity -= resolution * k * k / (2.0 * total);
        }
        modularity / (2.0 * total)
    }
}

/// Brandes' single-source pass, with its scratch arrays kept between
/// sources: a pass resets only the vertices it reached.
struct Walk {
    distance: Vec<f64>,
    paths: Vec<f64>,
    predecessors: Vec<Vec<usize>>,
    settled: Vec<bool>,
    dependency: Vec<f64>,
    order: Vec<usize>,
    /// Heap pops plus incidence entries scanned, over every pass.
    steps: u64,
}

impl Walk {
    fn new(n: usize) -> Self {
        Self {
            distance: vec![f64::INFINITY; n],
            paths: vec![0.0; n],
            predecessors: vec![Vec::new(); n],
            settled: vec![false; n],
            dependency: vec![0.0; n],
            order: Vec::new(),
            steps: 0,
        }
    }

    /// Dijkstra from `source`, then add each vertex's dependency (times
    /// `scale`) to `score`.
    fn pass(
        &mut self,
        source: usize,
        scale: f64,
        adjacency: &[Vec<(usize, f64)>],
        score: &mut [f64],
    ) {
        self.distance[source] = 0.0;
        self.paths[source] = 1.0;
        let mut queue = BinaryHeap::new();
        queue.push(Pending {
            distance: 0.0,
            vertex: source,
        });
        while let Some(Pending { vertex, .. }) = queue.pop() {
            self.steps += 1;
            if self.settled[vertex] {
                continue;
            }
            self.settled[vertex] = true;
            self.order.push(vertex);
            for &(other, length) in &adjacency[vertex] {
                self.steps += 1;
                if self.settled[other] {
                    continue;
                }
                let candidate = self.distance[vertex] + length;
                match compare(candidate, self.distance[other]) {
                    Ordering::Less => {
                        self.distance[other] = candidate;
                        self.paths[other] = self.paths[vertex];
                        self.predecessors[other].clear();
                        self.predecessors[other].push(vertex);
                        queue.push(Pending {
                            distance: candidate,
                            vertex: other,
                        });
                    }
                    Ordering::Equal => {
                        self.paths[other] += self.paths[vertex];
                        self.predecessors[other].push(vertex);
                    }
                    Ordering::Greater => {}
                }
            }
        }
        for &vertex in self.order.iter().rev() {
            for &predecessor in &self.predecessors[vertex] {
                self.dependency[predecessor] +=
                    self.paths[predecessor] / self.paths[vertex] * (1.0 + self.dependency[vertex]);
            }
            if vertex != source {
                score[vertex] += self.dependency[vertex] * scale;
            }
        }
        // Every vertex the source reached was settled: reset those.
        for &vertex in &self.order {
            self.distance[vertex] = f64::INFINITY;
            self.paths[vertex] = 0.0;
            self.settled[vertex] = false;
            self.dependency[vertex] = 0.0;
            self.predecessors[vertex].clear();
        }
        self.order.clear();
    }
}

/// The sources of one component (in vertex order) and their scale
/// ([`Undirected::betweenness_from`]).
pub(crate) fn choose(
    component: Vec<usize>,
    pivots: usize,
    keys: Option<&[u64]>,
) -> (Vec<usize>, f64) {
    let size = component.len();
    let pivots = pivots.max(1);
    if size <= pivots {
        return (component, 1.0);
    }
    let count = |value: usize| f64::from(u32::try_from(value).unwrap_or(u32::MAX));
    let chosen = match keys {
        Some(keys) => {
            let mut ranked = component;
            ranked.sort_unstable_by_key(|&vertex| (keys[vertex], vertex));
            ranked.truncate(pivots);
            ranked.sort_unstable();
            ranked
        }
        None => (0..pivots)
            .map(|step| component[step * size / pivots])
            .collect(),
    };
    (chosen, count(size) / count(pivots))
}

/// A stable key of an entity id (64-bit FNV-1a): the same id has the same
/// key on every run and every build, unlike the standard hasher's.
pub(crate) fn id_key(id: &str) -> u64 {
    id.bytes().fold(0xcbf2_9ce4_8422_2325, |hash, byte| {
        (hash ^ u64::from(byte)).wrapping_mul(0x0000_0100_0000_01b3)
    })
}

/// The connected components of `adjacency`, each in vertex order, ordered
/// by their first vertex.
fn components(adjacency: &[Vec<(usize, f64)>]) -> Vec<Vec<usize>> {
    let mut seen = vec![false; adjacency.len()];
    let mut components = Vec::new();
    let mut stack = Vec::new();
    for start in 0..adjacency.len() {
        if seen[start] {
            continue;
        }
        seen[start] = true;
        stack.push(start);
        let mut component = Vec::new();
        while let Some(vertex) = stack.pop() {
            component.push(vertex);
            for &(other, _) in &adjacency[vertex] {
                if !seen[other] {
                    seen[other] = true;
                    stack.push(other);
                }
            }
        }
        component.sort_unstable();
        components.push(component);
    }
    components
}

/// `igraph_cmp_epsilon`: `a` against `b`, equal within a relative epsilon.
fn compare(a: f64, b: f64) -> Ordering {
    if b.is_infinite() {
        return a.total_cmp(&b);
    }
    let difference = a - b;
    let scale = a.abs() + b.abs();
    if difference.abs() < PATH_EPSILON * scale.max(f64::MIN_POSITIVE) {
        Ordering::Equal
    } else {
        a.total_cmp(&b)
    }
}

/// A Dijkstra queue entry, nearest first.
#[derive(Debug, Clone, Copy)]
struct Pending {
    distance: f64,
    vertex: usize,
}

impl PartialEq for Pending {
    fn eq(&self, other: &Self) -> bool {
        self.cmp(other) == Ordering::Equal
    }
}

impl Eq for Pending {}

impl PartialOrd for Pending {
    fn partial_cmp(&self, other: &Self) -> Option<Ordering> {
        Some(self.cmp(other))
    }
}

impl Ord for Pending {
    fn cmp(&self, other: &Self) -> Ordering {
        // Reversed: `BinaryHeap` is a max-heap.
        other
            .distance
            .total_cmp(&self.distance)
            .then(other.vertex.cmp(&self.vertex))
    }
}
