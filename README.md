# w-popularity-parser-instagram

`instagram` parser for [w_popularity](https://github.com/suenot/w-popularity).

**Status:** stub. `FetchChannel` and `FetchRecentPosts` return `shared.ErrNotImplemented`.

## Strategy

- **Primary:** Graph API (business account)
- **Fallback:** camoufox

## Usage

```go
import parser "github.com/suenot/w-popularity-parser-instagram"

p := parser.New(parser.Config{Credential: os.Getenv("CRED")})
snap, err := p.FetchChannel(ctx, handle)
```

## License

MIT
