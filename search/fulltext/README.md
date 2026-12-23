# fulltext

Ranked search over prose, such as articles, tickets or product descriptions. It finds entries by their words and, if you supply an embedder, by their meaning.

It runs in your process on SQLite FTS5 and sqlite-vec, through `modernc.org/sqlite`. There is no cgo and no server.

## When to use it

| You want to search | Use |
|---|---|
| What an entry says | `fulltext` |
| Names held in a clicky collection | `search.CollectionSource` |
| Rows in a SQL database | `search.SQLIndex` |

## Quick start

```go
index, err := fulltext.Open(fulltext.Options{})
if err != nil {
	return err
}
defer index.Close()

const article search.Kind = "article"

err = index.Sync(ctx, "tenant-a", article, []fulltext.Doc{{
	Hit:  search.Hit{ID: "KB-1", Title: "Resetting a password"},
	Body: "Expired links cannot be used again. Request a new email instead.",
}})
if err != nil {
	return err
}

hits, err := index.Search(ctx, fulltext.Query{
	Scope: "tenant-a", Kind: article, Text: "expiring link", Limit: 20,
})
```

`Sync` takes the complete list for one scope and kind. It writes only what changed and removes what is missing from the list. Each `Hit.ID` must be set and unique within the list.

A scope keeps sets of entries apart, for example one per tenant. A kind is any name you choose for a type of entry; `search` predefines a few.

## Architecture

```mermaid
flowchart TB
    host["Host: search.Search"] --> source["Source<br/>loads entries when they are old"]
    source -->|Load| origin["Where entries come from<br/>API, files, database"]
    source -->|Sync| index["Index"]
    source -->|Search| index
    index --> memory[("SQLite in memory<br/>entries, words, vectors to search")]
    index <-->|saved after a change,<br/>loaded by Open| file[("Index file<br/>optional")]
    index -->|wakes after a Sync| worker["Embedding worker"]
    worker --> embedder["Embedder<br/>supplied by the host, optional"]
    worker --> kept[("Vector file<br/>optional, shared by processes")]
    worker -->|copies vectors| memory
```

### Components

| Component | File | Responsibility |
|---|---|---|
| `Index` | `index.go` | Owns the database, writes changes (`Sync`) and runs the search steps (`Search`) |
| Word matching | `words.go` | Builds the FTS5 queries: stems, parts of words, corrected spelling and `%` patterns |
| Embedding worker | `embed.go` | One goroutine per index that gives every entry its vectors |
| Ranking by meaning | `embed.go` | Finds the nearest vectors and merges them with the word ranking |
| Persistence | `persist.go` | Saves the index to a file and loads it again |
| `Source` | `source.go` | Adapts one scope and kind to `search.Source`, and decides when to load again |
| `Embedder` | supplied by the host | Turns text into vectors, in the process or outside it |

The package depends on `search` for `Hit`, `Kind` and `Degraded`, and on clicky's `textindex` for splitting names, `%` patterns and the spelling rules. Name search uses the same rules.

### Storage

There is one in-memory database per index, with a second one attached as `kept` for vectors. `kept` is the file at `Options.VectorPath`, or memory if that is empty.

| Table | Type | Holds |
|---|---|---|
| `docs` | table | Each entry's scope, kind, ID, title, body, hashes and the hit to return |
| `words` | FTS5, `porter` | Word stems of the title and body, ranked with `bm25()` |
| `parts` | FTS5, `trigram` | Every three characters of the ID, title and body |
| `spelled`, `terms` | FTS5, `fts5vocab` | Whole words, listed to correct a misspelled one |
| `near` | sqlite-vec `vec0` | The vectors that searches compare, partitioned by scope and kind |
| `placing` | table | The model whose vectors are in `near` |
| `reads` | table | When each scope and kind was last read |
| `kept.vectors` | table | Vectors by model and text hash, with the day they were last used |

The FTS5 tables are contentless: they hold only the index, and share the row ID of `docs`. The text itself is stored once, in `docs`.

### Writing

1. `Sync` hashes each entry and compares it with the one held under the same ID.
2. New and changed entries are written, and missing ones removed, in one transaction. Unchanged entries cost only the hash.
3. The embedding worker is woken. `Sync` does not wait for it.
4. The worker looks up each text in `kept.vectors` by hash, and embeds only the texts it does not find, 16 at a time.
5. It copies the vectors into `near`. If the model has changed, `near` is emptied and filled again.

Entries are findable by words as soon as `Sync` returns, and by meaning once the worker has finished.

### Searching

```mermaid
flowchart TB
    text["Text"] --> pattern{"Contains %?"}
    pattern -->|yes| scan["Match the pattern<br/>narrowed by parts"]
    pattern -->|no| every["1. Exact ID, every word,<br/>then every part of a word"]
    every -->|nothing found| corrected["2. Every word,<br/>with spelling corrected"]
    corrected -->|nothing found| any["3. Any word"]
    any --> embed{"Embedder?"}
    embed -->|yes| fuse["Merge with the nearest in meaning"]
    embed -->|no| hits["Hits"]
    fuse --> hits
    every -->|found| hits
    corrected -->|found| hits
    scan --> hits
```

The first step that finds something answers:

1. **Every word.** The entry whose ID is the text comes first, then entries holding every word, then entries holding every word inside other words. Word endings are ignored, and the last word may be unfinished.
2. **Corrected spelling.** Words that no entry holds are replaced by similar ones that some entry does.
3. **Any word.** Entries holding any of the words, merged with those closest in meaning if there is an embedder.

Title words count twice as much as body words. Names are split, so `order status` finds `UpdateOrderStatus`. GUIDs are ignored, except in `%` patterns and in a text that is an entry's whole ID.

A text containing `%` is a pattern instead: `%` stands for any characters, and case is ignored. Matches are ordered by ID.

### Merging words and meaning

BM25 scores and vector distances are not on the same scale. The merge uses relative score fusion:

1. Take the best 50 of each ranking.
2. Scale the scores in each to between 0 and 1.
3. Add them, with meaning counting 1.5 times.

A long entry has several vectors and is ranked by its nearest one. The search reads the 200 nearest vectors.

### Concurrency

`Index` is safe for concurrent use. It has one SQLite connection, so searches and writes take turns. Texts are embedded without holding the connection, so searches continue while the worker waits for the model.

Several processes can share one vector file, which uses SQLite's write-ahead log. Each process keeps its own entries, and its own copy of the vectors in `near`.

### What persists

Both files are optional and independent:

| Option | Holds | Saves a new process |
|---|---|---|
| `IndexPath` | Everything needed to search: entries, word indexes and the vectors in `near` | Waiting for the first load, and indexing |
| `VectorPath` | Every vector computed, by model and text | Computing vectors, also for entries that come back or that another process has embedded |

```go
index, err := fulltext.Open(fulltext.Options{
	IndexPath:  "/var/cache/app/text.db",
	VectorPath: "/var/cache/app/vectors.db",
	Embedder:   embedder,
	OnError:    func(err error) { log.Print(err) },
})
```

A search always runs on the database in memory. `IndexPath` is a copy of it:

- **Saving:** about 30 seconds after a change, and on `Close`. The copy is written beside the file and then replaces it, so the file is never half written. When nothing changed, the file is written again only once it is a day old, to record that the entries are still read. A save that fails goes to `OnError` and is tried again, after at most 10 minutes.
- **Loading:** `Open` copies the file into memory and checks it. The next `Sync` writes only the differences.
- **Freshness:** a `Source` answers from the loaded entries at once and always loads them again in the background. Until that ends, results are as old as the file.
- **Bad files:** a damaged file goes to `OnError`, and one from another version of the index is ignored. Either way the index starts empty and the file is replaced.
- **Clean-up:** entries whose scope and kind were not read for 30 days are dropped by `Open`.
- **Several processes:** they can use one `IndexPath`, but each replaces the file whole, so the last to save wins. `VectorPath` is properly shared.

`IndexPath` holds the text of the entries, readable only by its owner. Treat it like the data it came from. In a container, a file survives only if its folder is on a persistent volume.

### Relation to the clicky caches

clicky collections keep records in three tiers: L0, records in memory; L1, the in-process cache; and L2, a shared store such as Valkey. This index is not one of those tiers and stores nothing in them. It is a copy, private to the process, built from whatever `Load` returns:

```mermaid
flowchart LR
    origin["Origin<br/>API, files, database"] --> tiers["clicky collection<br/>L2, L1, L0"]
    tiers -->|Load| source["Source"]
    source -->|Sync| index["Index<br/>this process only"]
```

`Load` decides whether the caches are used. If it reads a collection, a reload is cheap and several processes share the L2 data behind it. If it reads the origin directly, every process pays for that read.

- **Invalidation:** a change in a cache does not reach the index by itself. It is found after the next load, which a search starts once the entries are older than `MaxAge`.
- **Several processes:** each keeps its own index in memory. They share vectors only if they share the file at `VectorPath`; vectors are not kept in L2, so processes on separate disks each compute their own.

`search.CollectionSource` differs: it searches a collection's own records and follows its changes directly.

### Design choices

| Choice | Reason |
|---|---|
| SQLite instead of a search server | Nothing to deploy, and it builds without cgo |
| Searching in memory, with a copy on disk | Searches do not wait for the disk or for other processes, whose entries may differ |
| Stopping at every word | In a small set of short entries, one that holds every word is usually the right one. This does not hold for large sets: see [Limits](#limits) |
| No partial ranking by meaning | While any entry lacks its vector, ranking only the others would hide it. The word ranking is returned with a warning |
| Vectors keyed by text hash | Entries with the same text share one, across scopes and processes |

## Keeping entries current

`Source` loads entries in the background and plugs into `search.Search`:

```go
source := fulltext.Source{
	Index: index, SourceName: "help-centre", SourceKind: article, Scope: "tenant-a",
	Load:   loadArticles, // func(context.Context) ([]fulltext.Doc, error)
	MaxAge: 5 * time.Minute,
	Wait:   1500 * time.Millisecond,
}
result := search.Search(ctx, []search.Source{source}, search.Options{Text: "password"})
```

- A search starts a load when the entries are older than `MaxAge`, and answers from the ones already held.
- Until the first load finishes, a search waits up to `Wait`.
- If a later load fails, the old entries stay and the result carries a warning.
- Set `Detach` if `Load` needs something that ends with the request, such as a database lease.

## Search by meaning

Pass an `Embedder` to `Open`:

```go
type Embedder interface {
	Model(ctx context.Context) (string, error)
	Embed(ctx context.Context, request EmbedRequest) ([][]float32, error)
}
```

- Vectors must have length 1.
- `Model` must return a new name whenever the vectors would differ.
- Entries are embedded in overlapping parts of 130 words. Only the first 12 parts are used, about 1,200 words.
- `Options.VectorPath` keeps vectors for the next process. Vectors unused for 30 days are deleted.
- `Options.OnError` receives embedding failures from the background.

### Models

This package contains no model and downloads none. The host chooses one and supplies it through its `Embedder`. gte-small has been used with it; the other two were benchmarked on the same kind of search. All are published on Hugging Face:

| Model | Files | Run in Go with | Suits |
|---|---|---|---|
| gte-small | 128 MB | An ONNX runtime | Prose, where accuracy matters most. It needs far more memory and time than the others, so consider a separate process |
| `minishlab/blink-8M` | 30 MB | [go-potion](https://github.com/trengrj/go-potion) | Prose, where memory and speed matter most |
| `minishlab/potion-code-16M-v2` | 32 MB | go-potion | Source code and the names in it |

go-potion is pure Go under the MIT licence. It downloads a missing model from the latest version on Hugging Face, into the folder named by `GO_POTION_HOME`. Accuracy depends on your entries, so compare models on your own searches.

In production, supply the model files yourself and check that they are there before calling it, so that a server neither goes online nor changes model unnoticed.

### Using several models

Vectors of different models do not compare, so an index has one `Embedder`. There are three ways to use models together:

| You want | Do this |
|---|---|
| Words and meaning | Set an `Embedder`. The index merges the two rankings, as described in [Merging words and meaning](#merging-words-and-meaning) |
| A different model for each type of entry, such as prose and code | Open one index per model, and give each `Source` its index and its own kind. `search.Search` groups hits by kind, so their scores are never compared |
| Two models for the same entries | Write an `Embedder` that calls both and joins their vectors, as below |

To join two vectors of length 1, multiply one by `√w` and the other by `√(1-w)`, and append them. The result has length 1, and its similarity is the weighted average of the two, with `w` the share of the first model. `Model` must name both models and the weight. Memory and embedding time are those of both models, and this has not been measured here.

Do not give two sources the same kind to combine models: their hits are listed one after the other, not merged.

To change the model of an index, return a new name from `Model`. The entries are embedded again in the background, and searches go by words until that is done. The vectors of the old model stay in `VectorPath` until unused for 30 days, so going back is quick.

## Errors

`*search.Degraded` means the hits are valid but the search was incomplete, for example because some entries have no vector yet. Handle it separately from other errors:

```go
var degraded *search.Degraded
if err != nil && !errors.As(err, &degraded) {
	return err
}
```

`search.Search` does this for you and reports it as `SourceResult.Warning`.

## Cost

Measured on an Apple silicon Mac, by words only:

| Entries | Indexing | Memory | One search | Loading a saved index |
|---|---|---|---|---|
| 731 | about 0.1 s | 16 MB | about 5 ms | about 0.03 s |
| 10,234 | about 0.9 s | 92 MB | about 40 ms | about 0.5 s |

Loading replaces reading the entries from their origin, which often takes far longer than indexing them.

An embedder adds the memory and time of its model.

## Limits

- Word endings are handled for English only.
- Only the first 100 different words of a search are used.
- **It suits hundreds to a few thousand short entries, not large sets of long ones.** Over 34,000 source files, some file held every word of most searches and was usually the wrong one. Stopping there put a right file in the first five for 37% of searches, against 59% when ranking by any word.
- An entry is ranked as a whole. Split long texts, such as source files, into parts before indexing them.
- The weights are fixed. They were tuned on short prose, not on source code.

## Tests

From this folder:

```sh
gavel test --work-dir . --skip-hooks --recursive=false
```
