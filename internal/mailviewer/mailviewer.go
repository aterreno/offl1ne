package mailviewer

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aterreno/offl1ne/internal/config"
)

// MessageMeta stores a compact index entry pointing directly into the .mbox file by byte offset.
type MessageMeta struct {
	ID      int      `json:"id"`
	Mbox    string   `json:"mbox"`
	Offset  int64    `json:"offset"`
	Length  int64    `json:"length"`
	Date    string   `json:"date"`
	DateTS  int64    `json:"date_ts"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Subject string   `json:"subject"`
	Labels  []string `json:"labels,omitempty"`
}

type MailIndex struct {
	IndexedAt time.Time     `json:"indexed_at"`
	Messages  []MessageMeta `json:"messages"`
}

// BuildOrLoadIndex scans all .mbox files in <vault>/data/mail once and caches a compact byte-offset index
// in <vault>/state/mail-index.json so browsing 50,000+ emails is instant with near-zero RAM.
func BuildOrLoadIndex(cfg *config.Config, forceRebuild bool, out io.Writer) (*MailIndex, error) {
	if out == nil {
		out = os.Stdout
	}
	idxPath := filepath.Join(cfg.StateDir(), "mail-index.json")
	if !forceRebuild {
		if data, err := os.ReadFile(idxPath); err == nil {
			var idx MailIndex
			if err := json.Unmarshal(data, &idx); err == nil && len(idx.Messages) > 0 {
				return &idx, nil
			}
		}
	}

	var mboxes []string
	_ = filepath.WalkDir(cfg.MailDir(), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".mbox") {
			mboxes = append(mboxes, path)
		}
		return nil
	})
	if len(mboxes) == 0 {
		return nil, fmt.Errorf("no .mbox files found in %s", cfg.MailDir())
	}

	idx := &MailIndex{IndexedAt: time.Now().UTC()}
	nextID := 1

	for _, mboxPath := range mboxes {
		fmt.Fprintf(out, "Indexing Gmail archive %s...\n", filepath.Base(mboxPath))
		if err := indexSingleMbox(mboxPath, idx, &nextID, out); err != nil {
			return nil, err
		}
	}

	// Sort newest-first like Gmail
	sort.Slice(idx.Messages, func(i, j int) bool {
		return idx.Messages[i].DateTS > idx.Messages[j].DateTS
	})
	for i := range idx.Messages {
		idx.Messages[i].ID = i + 1
	}

	if err := os.MkdirAll(filepath.Dir(idxPath), 0o755); err != nil {
		return nil, err
	}
	data, err := json.Marshal(idx)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(idxPath+".tmp", data, 0o644); err != nil {
		return nil, err
	}
	_ = os.Rename(idxPath+".tmp", idxPath)
	fmt.Fprintf(out, "Indexed %d emails into %s\n", len(idx.Messages), idxPath)
	return idx, nil
}

func indexSingleMbox(mboxPath string, idx *MailIndex, nextID *int, out io.Writer) error {
	f, err := os.Open(mboxPath)
	if err != nil {
		return err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 512*1024)
	var pos int64
	var msgStart int64 = -1
	inHeaders := false
	var hdrBuf bytes.Buffer
	dec := new(mime.WordDecoder)

	flush := func(endPos int64) {
		if msgStart < 0 || endPos <= msgStart {
			return
		}
		meta := parseHeaderSummary(hdrBuf.Bytes(), dec)
		meta.ID = *nextID
		*nextID++
		meta.Mbox = mboxPath
		meta.Offset = msgStart
		meta.Length = endPos - msgStart
		idx.Messages = append(idx.Messages, meta)
		if len(idx.Messages)%5000 == 0 {
			fmt.Fprintf(out, "  Indexed %d emails...\n", len(idx.Messages))
		}
	}

	for {
		line, err := r.ReadBytes('\n')
		lineLen := int64(len(line))
		if bytes.HasPrefix(line, []byte("From ")) && (pos == 0 || !inHeaders) {
			flush(pos)
			msgStart = pos + lineLen // RFC822 message starts right after the "From ..." separator line
			inHeaders = true
			hdrBuf.Reset()
		} else if inHeaders {
			if len(bytes.TrimSpace(line)) == 0 {
				inHeaders = false
			} else if hdrBuf.Len() < 64*1024 {
				hdrBuf.Write(line)
			}
		}
		pos += lineLen
		if err == io.EOF {
			flush(pos)
			break
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func parseHeaderSummary(rawHeaders []byte, dec *mime.WordDecoder) MessageMeta {
	rawHeaders = append(rawHeaders, '\r', '\n', '\r', '\n')
	msg, err := mail.ReadMessage(bytes.NewReader(rawHeaders))
	if err != nil {
		return MessageMeta{Subject: "(unparseable header)"}
	}
	decode := func(v string) string {
		if v == "" {
			return ""
		}
		if s, err := dec.DecodeHeader(v); err == nil {
			return s
		}
		return v
	}

	meta := MessageMeta{
		From:    decode(msg.Header.Get("From")),
		To:      decode(msg.Header.Get("To")),
		Subject: decode(msg.Header.Get("Subject")),
		Date:    msg.Header.Get("Date"),
	}
	if meta.Subject == "" {
		meta.Subject = "(no subject)"
	}
	if dt, err := msg.Header.Date(); err == nil {
		meta.DateTS = dt.Unix()
		meta.Date = dt.Format("2006-01-02 15:04")
	}
	if lbls := decode(msg.Header.Get("X-Gmail-Labels")); lbls != "" {
		for _, l := range strings.Split(lbls, ",") {
			l = strings.TrimSpace(l)
			if l != "" {
				meta.Labels = append(meta.Labels, l)
			}
		}
	}
	return meta
}

type FullMessage struct {
	Meta     MessageMeta `json:"meta"`
	HTMLBody string      `json:"html_body"`
	TextBody string      `json:"text_body"`
}

func readFullMessage(m MessageMeta) (*FullMessage, error) {
	f, err := os.Open(m.Mbox)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// Cap read at 15 MB to avoid blowing RAM on giant video attachments
	readLen := m.Length
	if readLen > 15*1024*1024 {
		readLen = 15 * 1024 * 1024
	}
	if _, err := f.Seek(m.Offset, io.SeekStart); err != nil {
		return nil, err
	}
	raw := make([]byte, readLen)
	n, err := io.ReadFull(f, raw)
	if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return nil, err
	}
	raw = raw[:n]

	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return &FullMessage{Meta: m, TextBody: string(raw)}, nil
	}

	full := &FullMessage{Meta: m}
	extractBody(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, full)
	return full, nil
}

func extractBody(ctHeader, cte string, body io.Reader, out *FullMessage) {
	mediaType, params, err := mime.ParseMediaType(ctHeader)
	if err != nil {
		mediaType = "text/plain"
	}

	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return
		}
		mr := multipart.NewReader(body, boundary)
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			extractBody(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part, out)
			_ = part.Close()
		}
		return
	}

	var decodedReader io.Reader = body
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		decodedReader = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		decodedReader = quotedprintable.NewReader(body)
	}

	data, _ := io.ReadAll(io.LimitReader(decodedReader, 4*1024*1024))
	if mediaType == "text/html" && out.HTMLBody == "" {
		out.HTMLBody = string(data)
	} else if strings.HasPrefix(mediaType, "text/plain") && out.TextBody == "" {
		out.TextBody = string(data)
	}
}

// Serve launches the fast local offline Gmail archive viewer on addr (default 127.0.0.1:8090).
func Serve(cfg *config.Config, addr string, rebuild bool, out io.Writer) error {
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	idx, err := BuildOrLoadIndex(cfg, rebuild, out)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, mailUIHTML)
	})

	mux.HandleFunc("/api/messages", func(w http.ResponseWriter, r *http.Request) {
		q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
		label := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("label")))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		const pageSize = 50

		var matched []MessageMeta
		for _, m := range idx.Messages {
			if label != "" {
				ok := false
				for _, l := range m.Labels {
					if strings.ToLower(l) == label {
						ok = true
						break
					}
				}
				if !ok {
					continue
				}
			}
			if q != "" {
				if !strings.Contains(strings.ToLower(m.Subject), q) &&
					!strings.Contains(strings.ToLower(m.From), q) &&
					!strings.Contains(strings.ToLower(m.To), q) {
					continue
				}
			}
			matched = append(matched, m)
		}

		total := len(matched)
		start := (page - 1) * pageSize
		if start > total {
			start = total
		}
		end := start + pageSize
		if end > total {
			end = total
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total":     total,
			"all_total": len(idx.Messages),
			"page":      page,
			"page_size": pageSize,
			"items":     matched[start:end],
		})
	})

	mux.HandleFunc("/api/message/", func(w http.ResponseWriter, r *http.Request) {
		idStr := strings.TrimPrefix(r.URL.Path, "/api/message/")
		id, err := strconv.Atoi(idStr)
		if err != nil || id < 1 || id > len(idx.Messages) {
			http.NotFound(w, r)
			return
		}
		full, err := readFullMessage(idx.Messages[id-1])
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if full.HTMLBody == "" {
			full.HTMLBody = "<pre style='white-space:pre-wrap;font-family:system-ui,sans-serif;line-height:1.5;color:#1f2328'>" + html.EscapeString(full.TextBody) + "</pre>"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(full)
	})

	fmt.Fprintf(out, "\nOffline Gmail Archive Viewer live at http://%s (%d emails indexed, 0 extra disk space)\n", addr, len(idx.Messages))
	return http.ListenAndServe(addr, mux)
}

const mailUIHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width,initial-scale=1" />
<title>offl1ne Mail — Local Gmail Archive</title>
<style>
  :root { --bg:#0d1117; --panel:#161b22; --border:#30363d; --text:#e6edf3; --muted:#8b949e; --accent:#58a6ff; }
  * { box-sizing:border-box; }
  body { margin:0; font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif; background:var(--bg); color:var(--text); height:100vh; display:flex; flex-direction:column; }
  header { display:flex; gap:12px; align-items:center; padding:12px 18px; border-bottom:1px solid var(--border); background:var(--panel); }
  header h1 { margin:0; font-size:1.1rem; white-space:nowrap; }
  header input { flex:1; max-width:520px; padding:8px 12px; border-radius:8px; border:1px solid var(--border); background:var(--bg); color:var(--text); font-size:0.92rem; }
  header select, header button { padding:8px 12px; border-radius:8px; border:1px solid var(--border); background:var(--bg); color:var(--text); cursor:pointer; }
  header .stats { margin-left:auto; color:var(--muted); font-size:0.85rem; }
  main { flex:1; display:grid; grid-template-columns:420px 1fr; min-height:0; }
  .list { border-right:1px solid var(--border); overflow-y:auto; }
  .item { padding:12px 14px; border-bottom:1px solid var(--border); cursor:pointer; }
  .item:hover, .item.active { background:#1f2630; }
  .item .top { display:flex; justify-content:space-between; gap:8px; font-size:0.82rem; color:var(--muted); margin-bottom:4px; }
  .item .from { font-weight:600; color:var(--text); overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .item .subj { font-size:0.92rem; color:#c9d1d9; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .pager { display:flex; justify-content:space-between; align-items:center; padding:10px 14px; border-top:1px solid var(--border); background:var(--panel); position:sticky; bottom:0; }
  .viewer { display:flex; flex-direction:column; min-height:0; }
  .viewer-head { padding:16px 20px; border-bottom:1px solid var(--border); background:var(--panel); }
  .viewer-head h2 { margin:0 0 8px; font-size:1.15rem; }
  .viewer-head .meta { font-size:0.84rem; color:var(--muted); line-height:1.5; }
  iframe { flex:1; border:0; background:#fff; width:100%; }
  .empty { padding:40px; color:var(--muted); text-align:center; }
</style>
</head>
<body>
<header>
  <h1>offl1ne Mail</h1>
  <input id="q" placeholder="Search subject, sender, or recipient..." />
  <select id="label">
    <option value="">All Mail</option>
    <option value="inbox">Inbox</option>
    <option value="sent">Sent</option>
    <option value="starred">Starred</option>
    <option value="important">Important</option>
  </select>
  <button id="go">Search</button>
  <div class="stats" id="stats">Loading...</div>
</header>
<main>
  <section class="list">
    <div id="items"></div>
    <div class="pager">
      <button id="prev">&larr; Prev</button>
      <span id="pageinfo"></span>
      <button id="next">Next &rarr;</button>
    </div>
  </section>
  <section class="viewer">
    <div class="viewer-head" id="vhead"><div class="empty">Select an email to read (100% offline from your local .mbox)</div></div>
    <iframe id="vframe" sandbox="allow-same-origin"></iframe>
  </section>
</main>
<script>
let page = 1, total = 0;
async function load() {
  const q = encodeURIComponent(document.getElementById('q').value);
  const label = encodeURIComponent(document.getElementById('label').value);
  const res = await fetch('/api/messages?page=' + page + '&q=' + q + '&label=' + label);
  const data = await res.json();
  total = data.total;
  document.getElementById('stats').textContent = total.toLocaleString() + ' / ' + data.all_total.toLocaleString() + ' emails';
  const pages = Math.max(1, Math.ceil(total / data.page_size));
  document.getElementById('pageinfo').textContent = 'Page ' + page + ' of ' + pages;
  const root = document.getElementById('items');
  root.innerHTML = '';
  for (const m of data.items) {
    const el = document.createElement('div');
    el.className = 'item';
    el.innerHTML = '<div class="top"><span class="from"></span><span>' + (m.date || '') + '</span></div><div class="subj"></div>';
    el.querySelector('.from').textContent = m.from || '(unknown)';
    el.querySelector('.subj').textContent = m.subject || '(no subject)';
    el.onclick = () => openMsg(m.id, el);
    root.appendChild(el);
  }
}
async function openMsg(id, el) {
  document.querySelectorAll('.item.active').forEach(x => x.classList.remove('active'));
  el.classList.add('active');
  const res = await fetch('/api/message/' + id);
  const full = await res.json();
  const h = document.getElementById('vhead');
  h.innerHTML = '<h2></h2><div class="meta"></div>';
  h.querySelector('h2').textContent = full.meta.subject;
  h.querySelector('.meta').textContent = 'From: ' + full.meta.from + '  |  To: ' + full.meta.to + '  |  Date: ' + full.meta.date;
  document.getElementById('vframe').srcdoc = full.html_body;
}
document.getElementById('go').onclick = () => { page = 1; load(); };
document.getElementById('q').onkeydown = e => { if (e.key === 'Enter') { page = 1; load(); } };
document.getElementById('label').onchange = () => { page = 1; load(); };
document.getElementById('prev').onclick = () => { if (page > 1) { page--; load(); } };
document.getElementById('next').onclick = () => { if (page * 50 < total) { page++; load(); } };
load();
</script>
</body>
</html>`
