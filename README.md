# w-popularity-parser-instagram

`instagram` parser for [w_popularity](https://github.com/suenot/w-popularity).

## Status

Best-effort public-HTML scrape implemented. A camoufox CDP skeleton is wired but
not yet active.

**Production caveat:** Instagram aggressively blocks logged-out HTTP scraping.
Public profiles currently still leak follower / following / posts counts in the
`og:description` meta tag, but Instagram changes this often. For reliable
operation you should run this parser behind **camoufox + a valid session
cookie** — the public path here is a fallback, not a primary.

## Strategy

1. **Primary (public HTML).** `GET https://www.instagram.com/<handle>/` with a
   realistic browser UA. Parse the `og:description` (and `name=description`)
   meta for the canonical
   `"<n> Followers, <n> Following, <n> Posts - …"` pattern. Supports `K`/`M`/`B`
   suffixes and thousands-separated integers.
2. **Fallback (camoufox).** When the public path returns an auth wall, the
   parser routes the request through camoufox via CDP. The skeleton is in place
   (`Config.CamoufoxURL`, `fetchViaCamoufox`); real CDP wiring is a TODO.

### Error mapping

| Condition                              | Returned error          |
| -------------------------------------- | ----------------------- |
| 200 OK but no counts meta              | `shared.ErrAuth`        |
| HTML redirect to `/accounts/login`     | `shared.ErrAuth`        |
| HTTP 404                               | `shared.ErrNotFound`    |
| HTTP 429                               | `shared.ErrRateLimited` |

`FetchRecentPosts` returns `(nil, nil)` on the logged-out path — Instagram
blocks media listings for guests.

## Usage

```go
import parser "github.com/suenot/w-popularity-parser-instagram"

p := parser.New(parser.Config{
    HTTPTimeout: 15 * time.Second,
    CamoufoxURL: os.Getenv("CAMOUFOX_URL"), // optional fallback
})
snap, err := p.FetchChannel(ctx, handle)
```

## License

MIT
