package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"google.golang.org/adk/v2/agent"

	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/chunkeval"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/embed"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/kgraph"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/mdblocks"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/vecindex"
)

// Source — документ, який прийшов на вхід конвеєра.
type Source struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "pdf" | "markdown"
}

// Document — документ після lossless-парсингу: увесь зміст у Markdown,
// таблиці — Markdown-таблицями із заголовками стовпчиків. Blocks — той самий
// Markdown, уже розкладений на заголовки / абзаци / списки / таблиці
// (internal/mdblocks). Саме з Blocks ви будуєте чанки.
type Document struct {
	ID       string           `json:"id"`
	Path     string           `json:"path"`
	Markdown string           `json:"markdown"`
	Blocks   []mdblocks.Block `json:"blocks"`
}

// Chunk — одиниця майбутньої бази знань Research Agent.
//
// Цей JSON-формат — контракт із ДЗ 6: labs6 читає саме такі чанки
// (див. labs6/testdata/chunks.json). Додавайте поля, але не перейменовуйте
// наявні — інакше ДЗ 6 не прочитає ваш індекс.
type Chunk struct {
	ID          string `json:"id"`
	DocumentID  string `json:"document_id"`
	ParentID    string `json:"parent_id,omitempty"`    // порожній для батьківських чанків
	Level       int    `json:"level"`                  // 0 = розділ, 1 = підрозділ, 2 = абзац/таблиця
	Kind        string `json:"kind"`                   // "heading" | "text" | "table" | "list"
	SectionPath string `json:"section_path,omitempty"` // напр. "2 Findings / 2.1 Security Findings"
	Text        string `json:"text"`
}

// Entity — сутність, витягнута з чанка (Vendor, Finding, Merchant, Contract…).
// SourceChunkID — provenance: без нього аудитор не знайде первинний фрагмент.
type Entity struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	Name          string `json:"name"`
	SourceChunkID string `json:"source_chunk_id"`
}

// Relation описує зв'язок між двома сутностями в одному рядку таблиці.
type Relation struct {
	From   string `json:"from"`
	Rel    string `json:"rel"`
	To     string `json:"to"`
	Source string `json:"source"`
}

// Batch тече вузлами після chunk: кожен вузол додає свою частину.
type Batch struct {
	Document     Document   `json:"document"`
	Chunks       []Chunk    `json:"chunks"`
	Entities     []Entity   `json:"entities,omitempty"`
	Relations    []Relation `json:"relations,omitempty"`
	VectorsAdded int        `json:"vectors_added"`
	NodesAdded   int        `json:"nodes_added"`
}

// MarkdownConverter перетворює PDF на Markdown. У main.go це docling-mcp
// (internal/docling); у тестах — фейк без мережі й без Python.
type MarkdownConverter interface {
	ToMarkdown(ctx context.Context, path string) (string, error)
}

// Stores — сховища, які наповнюють вузли index_*. Вони живуть поза графом:
// вузли лишаються функціями, а після прогону тест (або ваш A1) читає сховища
// напряму.
type Stores struct {
	Vector *vecindex.Index
	Graph  *kgraph.Graph
}

// NewStores повертає порожні in-memory сховища.
func NewStores() Stores {
	return Stores{Vector: vecindex.New(), Graph: kgraph.New()}
}

// load перевіряє вхід: шлях із повідомлення користувача → Source.
// Тип визначається за вмістом (magic bytes %PDF), а не лише за розширенням.
func load(_ agent.Context, path string) (Source, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return Source{}, fmt.Errorf("порожній шлях: введіть шлях до PDF або Markdown")
	}
	f, err := os.Open(path)
	if err != nil {
		return Source{}, fmt.Errorf("не вдалося прочитати %q: %w", path, err)
	}
	defer f.Close()
	head := make([]byte, 5)
	n, _ := f.Read(head)
	if bytes.HasPrefix(head[:n], []byte("%PDF-")) {
		return Source{Path: path, Kind: "pdf"}, nil
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".md", ".markdown", ".txt":
		return Source{Path: path, Kind: "markdown"}, nil
	}
	return Source{}, fmt.Errorf("%q: непідтримуваний формат — очікуємо PDF або Markdown", path)
}

// newParse повертає вузол parse. PDF іде в docling-mcp, Markdown читається як є;
// далі mdblocks розкладає Markdown на блоки.
//
// TODO(студент): перевірте на своєму PDF, що кожна таблиця вийшла цілою
// Markdown-таблицею із заголовками (mdblocks.Tables(doc.Blocks) — швидкий
// лічильник). Сканований PDF без текстового шару потребує OCR — docling уміє,
// але це повільніше; зазначте в README.
func newParse(conv MarkdownConverter) func(agent.Context, Source) (Document, error) {
	return func(ctx agent.Context, src Source) (Document, error) {
		var md string
		switch src.Kind {
		case "pdf":
			out, err := conv.ToMarkdown(ctx, src.Path)
			if err != nil {
				return Document{}, fmt.Errorf("parse %q: %w", src.Path, err)
			}
			md = out
		case "markdown":
			data, err := os.ReadFile(src.Path)
			if err != nil {
				return Document{}, fmt.Errorf("parse %q: %w", src.Path, err)
			}
			md = string(data)
		default:
			return Document{}, fmt.Errorf("parse: невідомий тип %q", src.Kind)
		}
		if strings.TrimSpace(md) == "" {
			return Document{}, fmt.Errorf("parse %q: порожній документ", src.Path)
		}
		return newDocument(documentID(src.Path), src.Path, md), nil
	}
}

// newDocument — єдиний спосіб зібрати Document: Blocks завжди відповідають
// Markdown. У своїх тестах будуйте документи теж через нього.
func newDocument(id, path, md string) Document {
	return Document{ID: id, Path: path, Markdown: md, Blocks: mdblocks.Parse(md)}
}

// documentID — стабільний ідентифікатор документа з імені файла.
func documentID(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

// chunk нарізає документ ієрархічно.
func chunk(_ agent.Context, doc Document) (Batch, error) {
	if strings.TrimSpace(doc.Markdown) == "" || len(doc.Blocks) == 0 {
		return Batch{}, fmt.Errorf("порожній документ")
	}

	var chunks []Chunk
	var currentParentID string
	var currentSectionPath string
	var sectionPathStack []string
	parentSeq := 0
	childSeq := 0

	for _, block := range doc.Blocks {
		if block.Kind == mdblocks.KindHeading {
			title := block.Title
			if title == "" {
				title = strings.TrimSpace(strings.TrimLeft(block.Text, "# "))
			}
			if block.Depth <= 1 || currentParentID == "" {
				parentSeq++
				currentParentID = fmt.Sprintf("%s:p%d", doc.ID, parentSeq)
				sectionPathStack = []string{title}
				currentSectionPath = title
				chunks = append(chunks, Chunk{
					ID:          currentParentID,
					DocumentID:  doc.ID,
					Level:       0,
					Kind:        "heading",
					SectionPath: currentSectionPath,
					Text:        title,
				})
			} else {
				if block.Depth-1 < len(sectionPathStack) {
					sectionPathStack = sectionPathStack[:block.Depth-1]
				}
				sectionPathStack = append(sectionPathStack, title)
				currentSectionPath = strings.Join(sectionPathStack, " / ")
			}
			continue
		}

		if currentParentID == "" {
			parentSeq++
			currentParentID = fmt.Sprintf("%s:p%d", doc.ID, parentSeq)
			pText := doc.ID
			if pText == "" {
				pText = "Document"
			}
			sectionPathStack = []string{pText}
			currentSectionPath = pText
			chunks = append(chunks, Chunk{
				ID:          currentParentID,
				DocumentID:  doc.ID,
				Level:       0,
				Kind:        "heading",
				SectionPath: currentSectionPath,
				Text:        pText,
			})
		}

		if block.Kind == mdblocks.KindTable {
			childSeq++
			chunks = append(chunks, Chunk{
				ID:          fmt.Sprintf("%s:c%d", doc.ID, childSeq),
				DocumentID:  doc.ID,
				ParentID:    currentParentID,
				Level:       2,
				Kind:        string(block.Kind),
				SectionPath: currentSectionPath,
				Text:        block.Text,
			})
			continue
		}

		if block.Kind == mdblocks.KindText && chunkeval.Tokens(block.Text) > maxChildTokens {
			rawSentences := splitSentences(block.Text)
			var sentences []string
			for _, s := range rawSentences {
				if chunkeval.Tokens(s) > maxChildTokens {
					sentences = append(sentences, splitWords(s, maxChildTokens)...)
				} else {
					sentences = append(sentences, s)
				}
			}
			var currentGroup []string
			currentTokens := 0
			for _, s := range sentences {
				sTokens := chunkeval.Tokens(s)
				if len(currentGroup) > 0 && currentTokens+sTokens > maxChildTokens {
					childSeq++
					chunks = append(chunks, Chunk{
						ID:          fmt.Sprintf("%s:c%d", doc.ID, childSeq),
						DocumentID:  doc.ID,
						ParentID:    currentParentID,
						Level:       2,
						Kind:        string(block.Kind),
						SectionPath: currentSectionPath,
						Text:        strings.Join(currentGroup, " "),
					})
					currentGroup = []string{s}
					currentTokens = sTokens
				} else {
					currentGroup = append(currentGroup, s)
					currentTokens += sTokens
				}
			}
			if len(currentGroup) > 0 {
				childSeq++
				chunks = append(chunks, Chunk{
					ID:          fmt.Sprintf("%s:c%d", doc.ID, childSeq),
					DocumentID:  doc.ID,
					ParentID:    currentParentID,
					Level:       2,
					Kind:        string(block.Kind),
					SectionPath: currentSectionPath,
					Text:        strings.Join(currentGroup, " "),
				})
			}
			continue
		}

		childSeq++
		chunks = append(chunks, Chunk{
			ID:          fmt.Sprintf("%s:c%d", doc.ID, childSeq),
			DocumentID:  doc.ID,
			ParentID:    currentParentID,
			Level:       2,
			Kind:        string(block.Kind),
			SectionPath: currentSectionPath,
			Text:        block.Text,
		})
	}

	return Batch{Document: doc, Chunks: chunks}, nil
}

func splitSentences(text string) []string {
	var sentences []string
	var cur strings.Builder
	runes := []rune(strings.TrimSpace(text))
	n := len(runes)
	for i := 0; i < n; i++ {
		cur.WriteRune(runes[i])
		if runes[i] == '.' || runes[i] == '!' || runes[i] == '?' {
			if i+1 == n || unicode.IsSpace(runes[i+1]) {
				s := strings.TrimSpace(cur.String())
				if s != "" {
					sentences = append(sentences, s)
				}
				cur.Reset()
				for i+1 < n && unicode.IsSpace(runes[i+1]) {
					i++
				}
			}
		}
	}
	if rem := strings.TrimSpace(cur.String()); rem != "" {
		sentences = append(sentences, rem)
	}
	if len(sentences) == 0 && strings.TrimSpace(text) != "" {
		sentences = []string{strings.TrimSpace(text)}
	}
	return sentences
}

// splitWords ділить довге речення на частини до maxTokens, якщо одне речення
// перевищує ліміт токенів.
func splitWords(text string, maxTokens int) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	var res []string
	var cur []string
	curTokens := 0
	for _, w := range words {
		wTok := chunkeval.Tokens(w)
		if len(cur) > 0 && curTokens+wTok > maxTokens {
			res = append(res, strings.Join(cur, " "))
			cur = []string{w}
			curTokens = wTok
		} else {
			cur = append(cur, w)
			curTokens += wTok
		}
	}
	if len(cur) > 0 {
		res = append(res, strings.Join(cur, " "))
	}
	return res
}

// maxChildTokens — стеля довжини текстового child (у chunkeval.Tokens).
// Таблиці на неї не зважають: краще великий цілий чанк, ніж дві половини.
const maxChildTokens = 200

// slug перетворює довільний текст на стабільний URL/ID-безпечний ідентифікатор.
func slug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
			b.WriteRune('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "item"
	}
	return res
}

func hasColumn(header []string, target string) bool {
	for _, h := range header {
		if strings.EqualFold(strings.TrimSpace(h), target) {
			return true
		}
	}
	return false
}

// knownAliases — підтверджені відповідності (gazetteer) для canonicalization (A2).
var knownAliases = map[string]string{
	"acme-bank":                  "acme-bank-jsc",
	"operatsijnyj-prybutok-ebit": "operatsijnyj-prybutok",
	"chystyj-dohid-kompanii":     "chystyj-dohid-vid-realizatsii",

	// Кириличні відповідності (згідно зі slug) для реального фінансового звіту:
	"операційний-прибуток-ebit": "операційний-прибуток",
	"чистий-дохід-компанії":     "чистий-дохід-від-реалізації",
	"чистий-дохід-млн-грн":      "чистий-дохід-від-реалізації",
	"складські-замовлення-тис":  "оброблені-складські-замовлення-тис",
}

// extractEntities витягує сутності з чанків Kind == "table".
func extractEntities(_ agent.Context, b Batch) (Batch, error) {
	for _, c := range b.Chunks {
		if c.Kind != "table" {
			continue
		}
		blocks := mdblocks.Parse(c.Text)
		if len(blocks) == 0 || blocks[0].Table == nil {
			continue
		}
		tbl := blocks[0].Table
		header := tbl.Header
		rows := tbl.Rows
		if len(header) == 0 || len(rows) == 0 {
			continue
		}

		hasVendor := hasColumn(header, "Vendor")
		hasFinding := hasColumn(header, "Finding ID") || hasColumn(header, "Finding")
		hasMerchant := hasColumn(header, "Merchant")

		if hasVendor || hasFinding || hasMerchant {
			for r := range rows {
				var rowVendor, rowFinding, rowMerchant *Entity
				if hasVendor {
					if v, ok := tbl.Cell(r, "Vendor"); ok && strings.TrimSpace(v) != "" {
						e := Entity{
							ID:            "vendor:" + slug(v),
							Type:          "Vendor",
							Name:          strings.TrimSpace(v),
							SourceChunkID: c.ID,
						}
						b.Entities = append(b.Entities, e)
						rowVendor = &e
					}
				}
				if hasFinding {
					findCol := "Finding ID"
					if !hasColumn(header, "Finding ID") {
						findCol = "Finding"
					}
					if f, ok := tbl.Cell(r, findCol); ok && strings.TrimSpace(f) != "" {
						e := Entity{
							ID:            "finding:" + slug(f),
							Type:          "Finding",
							Name:          strings.TrimSpace(f),
							SourceChunkID: c.ID,
						}
						b.Entities = append(b.Entities, e)
						rowFinding = &e
					}
				}
				if hasMerchant {
					if m, ok := tbl.Cell(r, "Merchant"); ok && strings.TrimSpace(m) != "" {
						e := Entity{
							ID:            "merchant:" + slug(m),
							Type:          "Merchant",
							Name:          strings.TrimSpace(m),
							SourceChunkID: c.ID,
						}
						b.Entities = append(b.Entities, e)
						rowMerchant = &e
					}
				}

				if rowVendor != nil && rowFinding != nil {
					b.Relations = append(b.Relations, Relation{
						From:   rowVendor.ID,
						Rel:    "has_finding",
						To:     rowFinding.ID,
						Source: c.ID,
					})
				}
				if rowMerchant != nil && rowVendor != nil {
					b.Relations = append(b.Relations, Relation{
						From:   rowMerchant.ID,
						Rel:    "has_vendor",
						To:     rowVendor.ID,
						Source: c.ID,
					})
				}
			}
		} else {
			// Фінансові або загальні таблиці: Metric — 1-а колонка, Value — інші колонки
			for _, row := range rows {
				if len(row) == 0 {
					continue
				}
				metricName := strings.TrimSpace(row[0])
				if metricName == "" {
					continue
				}
				metricEntity := Entity{
					ID:            "metric:" + slug(metricName),
					Type:          "Metric",
					Name:          metricName,
					SourceChunkID: c.ID,
				}
				b.Entities = append(b.Entities, metricEntity)

				for j := 1; j < len(row); j++ {
					val := strings.TrimSpace(row[j])
					if val == "" || val == "-" {
						continue
					}
					colName := ""
					if j < len(header) {
						colName = strings.TrimSpace(header[j])
					}
					valStr := val
					if colName != "" {
						valStr = fmt.Sprintf("%s=%s", colName, val)
					}
					valEntity := Entity{
						ID:            fmt.Sprintf("val:%s:%s", slug(metricName), slug(valStr)),
						Type:          "Value",
						Name:          valStr,
						SourceChunkID: c.ID,
					}
					b.Entities = append(b.Entities, valEntity)
					b.Relations = append(b.Relations, Relation{
						From:   metricEntity.ID,
						Rel:    "has_value",
						To:     valEntity.ID,
						Source: c.ID,
					})
				}
			}
		}
	}

	if len(b.Entities) > 0 {
		res, err := ResolveEntities(context.Background(), b.Entities, embed.New(), knownAliases)
		if err != nil {
			return b, fmt.Errorf("resolve entities: %w", err)
		}
		if len(res.Entities) > 0 {
			b.Entities = res.Entities
		}
		if len(res.IDRemap) > 0 {
			for i := range b.Relations {
				if target, ok := res.IDRemap[b.Relations[i].From]; ok {
					b.Relations[i].From = target
				}
				if target, ok := res.IDRemap[b.Relations[i].To]; ok {
					b.Relations[i].To = target
				}
			}
		}
		if qPath := os.Getenv("MERGE_QUEUE_OUT"); qPath != "" && len(res.ManualQueue) > 0 {
			if err := SaveMergeQueue(qPath, res.ManualQueue); err != nil {
				return b, fmt.Errorf("save merge queue to %q: %w", qPath, err)
			}
		}
	}

	return b, nil
}

// newIndexVector повертає вузол index_vector над idx.
func newIndexVector(idx *vecindex.Index) func(agent.Context, Batch) (Batch, error) {
	return func(_ agent.Context, b Batch) (Batch, error) {
		for _, c := range b.Chunks {
			if c.ParentID != "" {
				if err := idx.Add(c.ID, c.Text); err != nil {
					return b, fmt.Errorf("index_vector %q: %w", c.ID, err)
				}
				b.VectorsAdded++
			}
		}
		return b, nil
	}
}

// newIndexGraph повертає вузол index_graph над g.
func newIndexGraph(g *kgraph.Graph) func(agent.Context, Batch) (Batch, error) {
	return func(_ agent.Context, b Batch) (Batch, error) {
		for _, e := range b.Entities {
			var sources []string
			for _, part := range strings.Split(e.SourceChunkID, ",") {
				part = strings.TrimSpace(part)
				if part != "" && !slices.Contains(sources, part) {
					sources = append(sources, part)
				}
			}
			if len(sources) == 0 && e.SourceChunkID != "" {
				sources = []string{e.SourceChunkID}
			}
			added, err := g.AddNode(kgraph.Node{
				ID:      e.ID,
				Type:    e.Type,
				Name:    e.Name,
				Sources: sources,
			})
			if err != nil {
				return b, fmt.Errorf("index_graph node %q: %w", e.ID, err)
			}
			if added {
				b.NodesAdded++
			}
		}
		for _, rel := range b.Relations {
			if _, err := g.AddEdge(kgraph.Edge{
				From:   rel.From,
				Rel:    rel.Rel,
				To:     rel.To,
				Source: rel.Source,
			}); err != nil {
				return b, fmt.Errorf("index_graph edge %s -%s-> %s: %w", rel.From, rel.Rel, rel.To, err)
			}
		}
		return b, nil
	}
}

// exportChunks серіалізує зріз чанків у файл JSON.
func exportChunks(path string, chunks []Chunk) error {
	data, err := json.MarshalIndent(chunks, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal chunks: %w", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write chunks to %q: %w", path, err)
	}
	return nil
}

// report рахує статистику нарізки та зберігає chunks.json за потреби.
func report(_ agent.Context, b Batch) (string, error) {
	parents := 0
	children := 0
	for _, c := range b.Chunks {
		if c.ParentID == "" {
			parents++
		} else {
			children++
		}
	}

	docTables := mdblocks.Tables(b.Document.Blocks)
	var docTableTexts []string
	for _, t := range docTables {
		docTableTexts = append(docTableTexts, t.Text)
	}

	var chunkTexts []string
	for _, c := range b.Chunks {
		chunkTexts = append(chunkTexts, c.Text)
	}

	preserved := chunkeval.Preserved(docTableTexts, chunkTexts)
	sizes := chunkeval.Measure(chunkTexts)

	if outPath := os.Getenv("CHUNKS_OUT"); outPath != "" && len(b.Chunks) > 0 {
		if err := exportChunks(outPath, b.Chunks); err != nil {
			return "", fmt.Errorf("report export chunks to %q: %w", outPath, err)
		}
	}

	return fmt.Sprintf("Parents: %d\nChildren: %d\nTables: %d/%d preserved\nTokens: min/avg/max = %d/%.1f/%d",
		parents, children, preserved, len(docTableTexts), sizes.Min, sizes.Avg, sizes.Max), nil
}

// MergeCandidate описує пару сутностей, оцінену на подібність.
type MergeCandidate struct {
	Entity1 Entity  `json:"entity_1"`
	Entity2 Entity  `json:"entity_2"`
	Score   float64 `json:"score"`
	Action  string  `json:"action"` // "canonicalize" | "manual_queue" | "rejected"
	Reason  string  `json:"reason"`
}

// ResolutionResult містить канонізовані сутності, чергу на ручну перевірку та відхилені пари.
type ResolutionResult struct {
	Entities    []Entity          `json:"entities"`
	ManualQueue []MergeCandidate  `json:"manual_queue"`
	Canonical   []MergeCandidate  `json:"canonical"`
	Rejected    []MergeCandidate  `json:"rejected"`
	IDRemap     map[string]string `json:"id_remap,omitempty"`
}

// ResolveEntities виконує entity resolution над сутностями з урахуванням порогів:
// - score >= 0.95 та підтверджений alias (і однаковий тип) -> canonicalize;
// - 0.85 <= score < 0.95 (або >= 0.95 без підтвердженого alias) -> manual_queue;
// - score < 0.85 -> rejected.
func ResolveEntities(ctx context.Context, entities []Entity, emb embed.Embedder, aliases map[string]string) (ResolutionResult, error) {
	if len(entities) == 0 {
		return ResolutionResult{}, nil
	}
	if emb == nil {
		emb = embed.New()
	}

	names := make([]string, len(entities))
	for i, e := range entities {
		names[i] = e.Name
	}
	vecs, err := emb.Embed(ctx, names)
	if err != nil {
		return ResolutionResult{}, fmt.Errorf("embed entities: %w", err)
	}

	res := ResolutionResult{
		Entities: make([]Entity, len(entities)),
		IDRemap:  make(map[string]string),
	}
	copy(res.Entities, entities)

	mergedIndices := make(map[int]bool)

	for i := 0; i < len(entities); i++ {
		if mergedIndices[i] {
			continue
		}
		for j := i + 1; j < len(entities); j++ {
			if mergedIndices[j] {
				continue
			}
			e1 := entities[i]
			e2 := entities[j]
			if e1.Type == "Value" || e2.Type == "Value" {
				continue
			}
			score := embed.Cosine(vecs[i], vecs[j])

			sameType := e1.Type == e2.Type
			confirmedAlias := false
			s1 := slug(e1.Name)
			s2 := slug(e2.Name)
			if s1 == s2 {
				confirmedAlias = true
			} else if aliases != nil {
				a1 := aliases[s1]
				a2 := aliases[s2]
				if (a1 != "" && a1 == a2) || a1 == s2 || a2 == s1 {
					confirmedAlias = true
				}
			}

			cand := MergeCandidate{
				Entity1: e1,
				Entity2: e2,
				Score:   score,
			}

			switch {
			case score >= 0.95 && sameType && confirmedAlias:
				cand.Action = "canonicalize"
				cand.Reason = fmt.Sprintf("high similarity (%.4f) with confirmed alias and matching type %s", score, e1.Type)
				res.Canonical = append(res.Canonical, cand)
				mergedIndices[j] = true

				canonicalID := res.Entities[i].ID
				mergedID := e2.ID
				if mergedID != canonicalID {
					res.IDRemap[mergedID] = canonicalID
					for k, v := range res.IDRemap {
						if v == mergedID {
							res.IDRemap[k] = canonicalID
						}
					}
				}

				existingSources := strings.Split(res.Entities[i].SourceChunkID, ",")
				for _, s := range strings.Split(e2.SourceChunkID, ",") {
					s = strings.TrimSpace(s)
					if s != "" && !slices.Contains(existingSources, s) {
						existingSources = append(existingSources, s)
					}
				}
				res.Entities[i].SourceChunkID = strings.Join(existingSources, ",")
			case score >= 0.85:
				cand.Action = "manual_queue"
				if score >= 0.95 {
					cand.Reason = fmt.Sprintf("high similarity (%.4f) but missing confirmed alias or type mismatch (%s vs %s)", score, e1.Type, e2.Type)
				} else {
					cand.Reason = fmt.Sprintf("medium-high similarity (%.4f) in [0.85, 0.95) requiring human verification", score)
				}
				res.ManualQueue = append(res.ManualQueue, cand)
			default:
				cand.Action = "rejected"
				cand.Reason = fmt.Sprintf("low similarity (%.4f < 0.85)", score)
				res.Rejected = append(res.Rejected, cand)
			}
		}
	}

	var filtered []Entity
	for i, e := range res.Entities {
		if !mergedIndices[i] {
			filtered = append(filtered, e)
		}
	}
	res.Entities = filtered

	return res, nil
}

// SaveMergeQueue зберігає список кандидатів у форматі JSONL.
func SaveMergeQueue(path string, queue []MergeCandidate) error {
	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create %q: %w", path, err)
	}
	defer f.Close()

	enc := json.NewEncoder(f)
	for _, c := range queue {
		if err := enc.Encode(c); err != nil {
			return fmt.Errorf("encode queue item: %w", err)
		}
	}
	return nil
}
