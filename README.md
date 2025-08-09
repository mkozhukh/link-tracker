# Link Tracker

A fast, concurrent CLI tool for checking HTML links on websites. It validates both internal and external links, checks anchor references, and reports broken links.

## Features

- 🚀 **Concurrent link checking** with configurable worker pool
- 🔍 **Smart link classification**: Distinguishes between internal and external links based on domain and path
- ⚓ **Anchor validation**: Verifies that anchor links (`#section`) point to existing elements
- 🎯 **Focused crawling**: Stay within a specific subfolder/path on a domain
- 📊 **Progress tracking**: Verbose mode shows real-time checking progress
- ⏱️ **Configurable timeouts**: Adjust timeout for slow or fast networks
- 🛡️ **Resilient checking**: Automatic fallback from HEAD to GET requests for sites that block HEAD
- 🚫 **Template literal filtering**: Ignores JavaScript template literals and invalid URLs
- 🔒 **Binary file protection**: Detects and skips binary files when HEAD requests fail
- 🎭 **Browser impersonation**: Uses browser-like headers to avoid bot detection
- 📏 **Size limits**: Prevents downloading HTML pages larger than 1MB

## Installation

### Prerequisites

- Go 1.19 or higher

### Build from source

```bash
git clone https://github.com/mkozhukh/link-tracker.git
cd link-tracker
go build -o link-tracker .
```

### Install with go install

```bash
go install github.com/mkozhukh/link-tracker@latest
```

## Usage

### Basic usage

```bash
link-tracker https://example.com/docs
```

### Command-line options

```
Flags:
  -h, --help                    Show help
  -v, --verbose                 Enable verbose output (shows progress)
  -w, --workers int             Number of concurrent workers (default 10)
  -t, --timeout int             Request timeout in seconds (default 5)
      --max-links int           Maximum number of links to check (default 1000)
      --no-external             Ignore external links
      --exclude string          Exclude links starting with this string (can be used multiple times)
      --binary-check string     How to handle binary files when HEAD fails: 'skip' or 'error' (default 'skip')
      --double-check            Use GET for links that fail HEAD with 4xx errors (reduces false positives)
      --markdown                Output results in markdown format with clickable links
```

### Examples

#### Check a specific documentation section
```bash
link-tracker https://docs.example.com/api/v2
```
This will check all links within `/api/v2` path, treating links outside this path as external.

#### Verbose mode with progress tracking
```bash
link-tracker https://example.com/blog -v
```
Shows real-time progress: `[current/max] Checking: URL`

#### Fast checking with more workers
```bash
link-tracker https://example.com -w 20 -t 3
```
Uses 20 concurrent workers with 3-second timeout per request.

#### Check only internal links
```bash
link-tracker https://example.com/docs --no-external
```
Skips all external domain links, focusing only on internal site structure.

#### Exclude specific URL patterns
```bash
link-tracker https://example.com --exclude mailto: --exclude tel: --exclude https://tracking.com
```
Excludes email links, phone links, and all links to tracking.com.

#### Handle 403 errors with double-check
```bash
link-tracker https://example.com --double-check
```
Retries failed HEAD requests with GET to reduce false positives from servers that block HEAD.

#### Output results in markdown format
```bash
link-tracker https://example.com --markdown > report.md
```
Generates a markdown report with clickable links that can be saved to a file or viewed in any markdown viewer.

#### Check entire large website
```bash
link-tracker https://large-site.com --max-links 10000 -w 20
```
Increases the limit to check up to 10,000 links with 20 concurrent workers.

#### Combined options
```bash
link-tracker https://example.com/docs -v -w 15 -t 10 --max-links 5000 --no-external --double-check --markdown
```

## How it works

### Link Classification

- **Internal links**: Same domain AND within the specified subfolder path
- **External links**: Different domain OR outside the specified subfolder

For example, when checking `https://example.com/docs/api`:
- `https://example.com/docs/api/users` → Internal
- `https://example.com/docs/guides` → Internal (still in /docs)
- `https://example.com/blog` → External (outside /docs)
- `https://other.com/page` → External (different domain)

### Checking Strategy

1. **External links**: 
   - HEAD request to verify existence with browser headers (User-Agent, Referer)
   - Automatic fallback to GET with `Range: bytes=0-1023` if:
     - HEAD returns 403 (Forbidden) or 405 (Method Not Allowed)
     - HEAD returns any 4xx error when `--double-check` is enabled
     - HEAD fails with timeout or connection error
   - Accepts both 200 and 206 (Partial Content) as success
   - No content parsing

2. **Internal HTML pages**:
   - HEAD request to check content type
   - Skips binary files (images, PDFs, archives) when HEAD fails
   - GET request to fetch and parse HTML (max 1MB)
   - Extracts all links and anchors
   - Adds discovered links to the checking queue

3. **Non-HTML resources**:
   - HEAD request to verify existence
   - Binary file detection based on file extension
   - Configurable behavior via `--binary-check` flag
   - No content parsing

### Output

The tool reports:

- **Errors** (❌): Broken links with HTTP status codes or connection errors
- **Warnings** (⚠️): Missing anchor references
- **Summary**: Total number of links checked

#### Standard output:
```
=== Link Check Results ===
Checked 237 links

❌ Broken Links:
  ERROR: https://example.com/page1 -> https://example.com/missing (HTTP 404)
  ERROR: https://example.com/page2 -> https://broken.link/page (connection timeout)

⚠️  Warnings:
  WARNING: https://example.com/docs -> https://example.com/docs#missing-section (Anchor '#missing-section' not found on page)
```

#### Markdown output (with `--markdown` flag):
```markdown
# Link Check Results

**Checked 237 links**

## ❌ Broken Links

- **ERROR**: [https://example.com/page1](https://example.com/page1) → `https://example.com/missing` (HTTP 404)
- **ERROR**: [https://example.com/page2](https://example.com/page2) → `https://broken.link/page` (connection timeout)

## ⚠️ Warnings

- **WARNING**: [https://example.com/docs](https://example.com/docs) → [https://example.com/docs#missing-section](https://example.com/docs#missing-section) (Anchor '#missing-section' not found on page)
```

## Advanced Usage

### Reducing False Positives

Many websites block HEAD requests or return 403 errors for bot-like requests. Use these options to improve accuracy:

```bash
# Enable double-check for all 4xx errors
link-tracker https://example.com --double-check

# Exclude problematic URL patterns
link-tracker https://example.com --exclude https://cdn.example.com --exclude /api/
```

### Performance Tuning

```bash
# For fast, reliable sites - increase workers, decrease timeout
link-tracker https://fast-site.com -w 30 -t 2

# For slow or rate-limited sites - decrease workers, increase timeout
link-tracker https://slow-site.com -w 5 -t 15

# For large sites - increase max links limit
link-tracker https://docs.example.com --max-links 5000

# For complete site validation (be careful with external sites)
link-tracker https://my-site.com --max-links 50000 -w 20
```

## Limitations

- Default maximum 1000 links per session (configurable via `--max-links`)
- HTML pages larger than 1MB are skipped with a warning
- Default 5-second timeout per request (configurable)
- Channel buffer is automatically set to 10x the max-links value
- Respects robots.txt is not implemented
- No authentication support for protected pages
- No JavaScript execution (static HTML parsing only)

## License

MIT License

Copyright (c) 2024

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## Contributing

Contributions are welcome! Please feel free to submit a Pull Request.

## Author

Created with ❤️ by the community