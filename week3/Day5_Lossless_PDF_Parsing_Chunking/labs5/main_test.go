// Скелет тестів для ДЗ 5.
//
// Homework.md, пункт 7, вимагає табличні тести на кожен вузол графа через
// agent.StrictContextMock — і `go test ./...` зеленим. Цей файл дає готову
// форму, щоб ви не витрачали перші 40 хвилин на «як узагалі підсунути
// agent.Context у функцію вузла».
//
// ЯК ЦИМ КОРИСТУВАТИСЬ
//
//	go test ./...            — зараз зелено: тести перевіряють ЗАГЛУШКИ
//	                           (один гігантський чанк — це поточна поведінка).
//	                           Це навмисно: зелений старт означає, що
//	                           середовище живе, і далі ви ламаєте тести
//	                           свідомо, а не воюєте з інструментами.
//
// Ваш шлях: реалізуєте TODO у pipeline.go → тести нижче ПАДАЮТЬ, бо вони
// описують стару поведінку → переписуєте їх під нову. Місця, які треба
// переписати, позначені TODO(студент). Тест «таблиця не ріжеться»
// (TestChunk_TableStaysWhole) уже описує ЦІЛЬОВУ поведінку і має падати, доки
// chunk — заглушка: це контракт ДЗ, а не заготовка. Він єдиний тут із t.Skip —
// зніміть skip, коли візьметесь за chunking.
//
// Тестам не потрібні ні Python, ні docling: PDF-шлях перевіряється фейковим
// конвертером (fakeConverter). Справжній docling-mcp перевіряє opt-in тест
// internal/docling (DOCLING_E2E=1), а його реальний вихід для тестового PDF
// збережено в testdata/ledgerworks_soc2.docling.md.
//
// Чому StrictContextMock, а не nil: вузли приймають agent.Context. Передати
// туди nil можна лише доти, доки ви його не використовуєте; щойно у вашому
// коді з'явиться ctx.InvocationID() або емісія події, nil дасть panic у
// найгіршому місці — у проді. StrictContextMock панікує ГУЧНО і одразу на
// будь-якому методі, про який ви не подумали, тож помилка знаходиться в тесті,
// а не на демо.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/adk/v2/agent"

	"github.com/dimetron/ai-eng-course/labs/internal/labrun"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/chunkeval"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/embed"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/kgraph"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/mdblocks"
	"github.com/dimetron/ai-eng-course/labs/week3/Day5_Lossless_PDF_Parsing_Chunking/labs5/internal/vecindex"
)

// nodeCtx — суворий фейк agent.Context. Вбудований StrictContextMock означає:
// будь-який метод, який ваш вузол викличе, а ми його тут не передбачили,
// впаде з panic, а не поверне тихо нульове значення.
type nodeCtx struct {
	agent.StrictContextMock
}

func newNodeCtx() *nodeCtx {
	return &nodeCtx{StrictContextMock: agent.NewStrictContextMock(context.Background())}
}

// fakeConverter підміняє docling-mcp: повертає заданий Markdown або помилку.
type fakeConverter struct {
	markdown string
	err      error
}

func (f fakeConverter) ToMarkdown(context.Context, string) (string, error) {
	return f.markdown, f.err
}

const (
	fixtureMD     = "testdata/ledgerworks_soc2.md"
	fixturePDF    = "testdata/ledgerworks_soc2.pdf"
	fixtureDocMD  = "testdata/ledgerworks_soc2.docling.md"
	fixtureTables = 3
)

// --- Вузол load --------------------------------------------------------------

func TestLoad(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	docx := filepath.Join(dir, "doc.docx")
	if err := os.WriteFile(docx, []byte("PK\x03\x04"), 0o600); err != nil {
		t.Fatalf("підготовка фікстури: %v", err)
	}

	tests := []struct {
		name     string
		path     string
		wantKind string
		wantErr  bool
	}{
		{name: "markdown", path: fixtureMD, wantKind: "markdown"},
		{name: "pdf за magic bytes", path: fixturePDF, wantKind: "pdf"},
		{name: "пробіли навколо шляху", path: "  " + fixtureMD + "\n", wantKind: "markdown"},
		{name: "файла немає", path: filepath.Join(dir, "ghost.md"), wantErr: true},
		{name: "порожній шлях", path: "", wantErr: true},
		{name: "непідтримуваний формат", path: docx, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := load(newNodeCtx(), tt.path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("load(%q) = %+v, err = nil; очікували помилку", tt.path, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("load(%q) error = %v", tt.path, err)
			}
			if got.Kind != tt.wantKind {
				t.Errorf("load(%q).Kind = %q, очікували %q", tt.path, got.Kind, tt.wantKind)
			}
		})
	}
}

// --- Вузол parse -------------------------------------------------------------

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		conv     fakeConverter
		src      Source
		contains string
		wantErr  string
	}{
		{name: "markdown читається як є", src: Source{Path: fixtureMD, Kind: "markdown"}, contains: "| F-101"},
		{name: "pdf іде в конвертер", conv: fakeConverter{markdown: "| a |\n|---|\n| 1 |"}, src: Source{Path: fixturePDF, Kind: "pdf"}, contains: "| 1 |"},
		{name: "помилка конвертера", conv: fakeConverter{err: errors.New("docling down")}, src: Source{Path: fixturePDF, Kind: "pdf"}, wantErr: "docling down"},
		{name: "порожній результат", conv: fakeConverter{markdown: "  \n"}, src: Source{Path: fixturePDF, Kind: "pdf"}, wantErr: "порожній"},
		{name: "markdown-файла немає", src: Source{Path: "testdata/ghost.md", Kind: "markdown"}, wantErr: "ghost.md"},
		{name: "невідомий тип", src: Source{Path: fixtureMD, Kind: "docx"}, wantErr: "невідомий тип"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := newParse(tt.conv)(newNodeCtx(), tt.src)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parse() err = %v, очікували %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parse() error = %v", err)
			}
			if got.ID != "ledgerworks_soc2" {
				t.Errorf("Document.ID = %q, очікували ім'я файла без розширення", got.ID)
			}
			if !strings.Contains(got.Markdown, tt.contains) {
				t.Errorf("Markdown не містить %q", tt.contains)
			}
		})
	}
}

// TestDoclingFixtureKeepsTables фіксує, що дає docling на тестовому PDF: усі
// три таблиці — цілими, із заголовками. Зверніть увагу на пастку: docling
// сплющує рівні заголовків — і "1 Scope", і "1.1 Vendors in scope" стають
// "##". Ієрархію для Parent-Child доведеться відновлювати з нумерації розділів.
func TestDoclingFixtureKeepsTables(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(fixtureDocMD)
	if err != nil {
		t.Fatal(err)
	}
	md := string(data)
	if got := strings.Count(md, "\n|--"); got != fixtureTables {
		t.Errorf("таблиць у виході docling = %d, очікували %d", got, fixtureTables)
	}
	if strings.Contains(md, "\n### ") {
		t.Log("docling повернув ### — рівні заголовків збережено; перевірте свою логіку ієрархії")
	}
}

// --- Вузол chunk -------------------------------------------------------------

// TestChunk_Hierarchy перевіряє ієрархію: h1/depth 1 створює parent,
// children мають parent_id та section_path, стабільні ID, неявний parent до першого заголовка.
func TestChunk_Hierarchy(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		md           string
		wantParents  int
		wantChildren int
		check        func(t *testing.T, b Batch)
	}{
		{
			name:         "heading depth 1 creates parent and child has parent_id",
			md:           "# 1 Scope\n\nParagraph text.\n",
			wantParents:  1,
			wantChildren: 1,
			check: func(t *testing.T, b Batch) {
				if len(b.Chunks) < 2 {
					t.Fatalf("chunks count = %d, want at least 2", len(b.Chunks))
				}
				p := b.Chunks[0]
				c := b.Chunks[1]
				if p.Level != 0 || p.ParentID != "" {
					t.Errorf("parent level=%d parent_id=%q, want 0 and empty", p.Level, p.ParentID)
				}
				if c.Level != 2 || c.ParentID != p.ID {
					t.Errorf("child level=%d parent_id=%q, want 2 and %q", c.Level, c.ParentID, p.ID)
				}
				if c.DocumentID != "d1" {
					t.Errorf("child DocumentID = %q, want d1", c.DocumentID)
				}
			},
		},
		{
			name:         "nested headings update section_path",
			md:           "# 1 Scope\n\n## 1.1 Vendors\n\nVendor list paragraph.\n",
			wantParents:  1,
			wantChildren: 1,
			check: func(t *testing.T, b Batch) {
				if len(b.Chunks) < 2 {
					t.Fatalf("chunks count = %d, want at least 2", len(b.Chunks))
				}
				c := b.Chunks[1]
				if !strings.Contains(c.SectionPath, "1.1 Vendors") {
					t.Errorf("child section_path = %q, want containing '1.1 Vendors'", c.SectionPath)
				}
			},
		},
		{
			name:         "text before first heading gets implicit parent",
			md:           "Intro paragraph before any heading.\n\n# 1 Section\n\nBody text.\n",
			wantParents:  2,
			wantChildren: 2,
			check: func(t *testing.T, b Batch) {
				if len(b.Chunks) < 2 {
					t.Fatalf("chunks count = %d, want at least 2", len(b.Chunks))
				}
				firstParent := b.Chunks[0]
				firstChild := b.Chunks[1]
				if firstParent.ParentID != "" || firstParent.Level != 0 {
					t.Errorf("implicit parent level=%d, parent_id=%q", firstParent.Level, firstParent.ParentID)
				}
				if firstChild.ParentID != firstParent.ID {
					t.Errorf("firstChild.ParentID = %q, want %q", firstChild.ParentID, firstParent.ID)
				}
			},
		},
		{
			name:         "stable IDs across runs",
			md:           "# 1 Scope\n\nParagraph text.\n",
			wantParents:  1,
			wantChildren: 1,
			check: func(t *testing.T, b Batch) {
				b2, err := chunk(newNodeCtx(), newDocument("d1", "", "# 1 Scope\n\nParagraph text.\n"))
				if err != nil {
					t.Fatalf("second chunk() err = %v", err)
				}
				if len(b.Chunks) != len(b2.Chunks) {
					t.Fatalf("chunks count mismatch: %d vs %d", len(b.Chunks), len(b2.Chunks))
				}
				for i := range b.Chunks {
					if b.Chunks[i].ID != b2.Chunks[i].ID {
						t.Errorf("chunk[%d] ID changed across runs: %q vs %q", i, b.Chunks[i].ID, b2.Chunks[i].ID)
					}
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := chunk(newNodeCtx(), newDocument("d1", "", tt.md))
			if err != nil {
				t.Fatalf("chunk() error = %v", err)
			}
			var parents, children int
			for _, c := range got.Chunks {
				if c.ParentID == "" {
					parents++
				} else {
					children++
				}
			}
			if parents != tt.wantParents {
				t.Errorf("parents = %d, want %d", parents, tt.wantParents)
			}
			if children != tt.wantChildren {
				t.Errorf("children = %d, want %d", children, tt.wantChildren)
			}
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

func TestChunk_EmptyDocumentIsError(t *testing.T) {
	t.Parallel()
	if _, err := chunk(newNodeCtx(), Document{}); err == nil {
		t.Fatal("chunk(порожній) = nil error; порожній документ має бути помилкою")
	}
}

// TestChunk_LongTextSplitBySentenceNotTable перевіряє, що текст понад maxChildTokens
// розбивається по реченнях, а KindTable зберігається цілим одним чанком.
func TestChunk_LongTextSplitBySentenceNotTable(t *testing.T) {
	t.Parallel()
	sentence := "Це тестове речення для перевірки розбиття довгого тексту на менші частини. "
	var longText strings.Builder
	for range 30 {
		longText.WriteString(sentence)
	}

	var largeTable strings.Builder
	largeTable.WriteString("| Col1 | Col2 | Col3 |\n|---|---|---|\n")
	for i := range 50 {
		largeTable.WriteString(fmt.Sprintf("| Row %d data | Value %d description | Notes %d extra |\n", i, i, i))
	}

	md := "# 1 Test Section\n\n" + longText.String() + "\n\n" + largeTable.String()
	got, err := chunk(newNodeCtx(), newDocument("d_split", "", md))
	if err != nil {
		t.Fatalf("chunk() error = %v", err)
	}

	var textChildren, tableChildren []Chunk
	for _, c := range got.Chunks {
		if c.ParentID == "" {
			continue
		}
		switch c.Kind {
		case "text":
			textChildren = append(textChildren, c)
		case "table":
			tableChildren = append(tableChildren, c)
		}
	}

	if len(textChildren) <= 1 {
		t.Errorf("довгий текст мав розбитися на кілька child chunks, отримано %d", len(textChildren))
	}
	for i, c := range textChildren {
		tokens := chunkeval.Tokens(c.Text)
		if tokens > maxChildTokens {
			t.Errorf("text child #%d перевищує maxChildTokens (%d > %d)", i, tokens, maxChildTokens)
		}
	}

	if len(tableChildren) != 1 {
		t.Errorf("велика таблиця має залишатися РІВНО одним child chunk, отримано %d", len(tableChildren))
	}
}

// TestChunk_TableStaysWhole — КОНТРАКТ ДЗ, а не заготовка.
func TestChunk_TableStaysWhole(t *testing.T) {
	data, err := os.ReadFile(fixtureDocMD)
	if err != nil {
		t.Fatal(err)
	}
	got, err := chunk(newNodeCtx(), newDocument("ledgerworks_soc2", fixtureDocMD, string(data)))
	if err != nil {
		t.Fatalf("chunk() error = %v", err)
	}

	var tables []Chunk
	for _, c := range got.Chunks {
		if c.Kind == "table" {
			tables = append(tables, c)
		}
	}
	if len(tables) != fixtureTables {
		t.Fatalf("чанків типу table = %d, очікували %d — таблицю розрізано або втрачено", len(tables), fixtureTables)
	}
	wantRows := map[string][]string{
		"Vendor":     {"Acme Bank JSC", "Northwind Cloud", "Globex Payments"},
		"Finding ID": {"F-101", "F-102", "F-103", "F-104", "F-105", "Severity"},
		"Merchant":   {"A-114", "A-207", "A-331", "NBU 2026 requirement"},
	}
	for header, rows := range wantRows {
		var whole bool
		for _, c := range tables {
			if !strings.HasPrefix(firstTableRow(c.Text), "| "+header) {
				continue
			}
			whole = true
			for _, row := range rows {
				if !strings.Contains(c.Text, row) {
					whole = false
					t.Errorf("у таблиці %q немає %q — рядок або заголовок втрачено:\n%s", header, row, c.Text)
				}
			}
			if c.ParentID == "" {
				t.Errorf("таблиця %q без ParentID — зв'язок із розділом втрачено", header)
			}
		}
		if !whole {
			t.Errorf("таблицю з заголовком %q не знайдено цілою", header)
		}
	}
}

// firstTableRow — перший рядок таблиці (рядок заголовків), щоб "Vendor" у
// таблиці знахідок не сплутати з таблицею вендорів.
func firstTableRow(text string) string {
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "|") {
			return line
		}
	}
	return ""
}

// --- Вузли extract_entities / index_vector / index_graph ---------------------

// TestExtractEntities перевіряє витягування сутностей із табличних чанків.
func TestExtractEntities(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		batch     Batch
		wantCount int
		check     func(t *testing.T, ents []Entity)
	}{
		{
			name:      "порожній batch",
			batch:     Batch{},
			wantCount: 0,
		},
		{
			name: "таблиця вендорів або метрик",
			batch: Batch{
				Chunks: []Chunk{
					{
						ID:   "c-tbl-1",
						Kind: "table",
						Text: "| Vendor | Service | Report |\n|---|---|---|\n| Acme Bank JSC | Acquiring | SOC2 |\n| Northwind Cloud | Hosting | SOC2 |",
					},
				},
			},
			wantCount: 2,
			check: func(t *testing.T, ents []Entity) {
				for _, e := range ents {
					if e.SourceChunkID != "c-tbl-1" {
						t.Errorf("SourceChunkID = %q, want c-tbl-1", e.SourceChunkID)
					}
					if e.ID == "" || e.Name == "" || e.Type == "" {
						t.Errorf("Entity має неповні поля: %+v", e)
					}
				}
			},
		},
		{
			name: "текстові чанки ігноруються",
			batch: Batch{
				Chunks: []Chunk{
					{ID: "c-txt", Kind: "text", Text: "Plain text with Acme Bank JSC mention."},
				},
			},
			wantCount: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := extractEntities(newNodeCtx(), tt.batch)
			if err != nil {
				t.Fatalf("extractEntities() error = %v", err)
			}
			if len(got.Entities) < tt.wantCount {
				t.Fatalf("кількість сутностей = %d, очікували щонайменше %d", len(got.Entities), tt.wantCount)
			}
			if tt.check != nil {
				tt.check(t, got.Entities)
			}
		})
	}
}

// TestIndexVector перевіряє, що індексуються лише child chunks (ParentID != ""),
// а parents не потрапляють у векторний індекс.
func TestIndexVector(t *testing.T) {
	t.Parallel()
	idx := vecindex.New()
	node := newIndexVector(idx)

	batch := Batch{
		Chunks: []Chunk{
			{ID: "p1", ParentID: "", Level: 0, Kind: "heading", Text: "1 Scope"},
			{ID: "c1", ParentID: "p1", Level: 2, Kind: "text", Text: "Scope details"},
			{ID: "c2", ParentID: "p1", Level: 2, Kind: "table", Text: "| A | B |\n|---|---|\n| 1 | 2 |"},
		},
	}

	got, err := node(newNodeCtx(), batch)
	if err != nil {
		t.Fatalf("index_vector error = %v", err)
	}

	if got.VectorsAdded != 2 {
		t.Errorf("VectorsAdded = %d, want 2 (only children)", got.VectorsAdded)
	}
	if idx.Len() != 2 {
		t.Errorf("idx.Len() = %d, want 2", idx.Len())
	}
}

// TestIndexGraph перевіряє додавання сутностей до графа, злиття provenance
// та відсутність дублювання (NodesAdded++ лише на новий вузол).
func TestIndexGraph(t *testing.T) {
	t.Parallel()
	g := kgraph.New()
	node := newIndexGraph(g)

	batch := Batch{
		Entities: []Entity{
			{ID: "vendor:acme", Type: "Vendor", Name: "Acme Bank JSC", SourceChunkID: "c1"},
			{ID: "finding:f101", Type: "Finding", Name: "F-101", SourceChunkID: "c1"},
		},
	}

	got, err := node(newNodeCtx(), batch)
	if err != nil {
		t.Fatalf("index_graph error = %v", err)
	}
	if got.NodesAdded != 2 {
		t.Errorf("NodesAdded = %d, want 2", got.NodesAdded)
	}

	// Повторне додавання тієї самої сутності з іншим SourceChunkID: злиття provenance
	batch2 := Batch{
		Entities: []Entity{
			{ID: "vendor:acme", Type: "Vendor", Name: "Acme Bank JSC", SourceChunkID: "c2"},
		},
	}
	got2, err := node(newNodeCtx(), batch2)
	if err != nil {
		t.Fatalf("index_graph repeat error = %v", err)
	}
	if got2.NodesAdded != 0 {
		t.Errorf("NodesAdded for duplicate = %d, want 0", got2.NodesAdded)
	}
	n, ok := g.Node("vendor:acme")
	if !ok {
		t.Fatal("vendor:acme not found in graph")
	}
	if len(n.Sources) != 2 {
		t.Errorf("Sources count = %d, want 2 (provenance merge)", len(n.Sources))
	}
}

// TestIndexGraph_CanonicalizedRelationsRemapped перевіряє, що після канонізації
// та переприв'язування ребер index_graph не падає з unknown node, а provenance
// містить окремі ідентифікатори джерел.
func TestIndexGraph_CanonicalizedRelationsRemapped(t *testing.T) {
	t.Parallel()
	g := kgraph.New()
	node := newIndexGraph(g)

	batch := Batch{
		Entities: []Entity{
			{ID: "metric:operatsijnyj-prybutok", Type: "Metric", Name: "Операційний прибуток", SourceChunkID: "c4,c15"},
			{ID: "val:7-2", Type: "Value", Name: "2025=7,2", SourceChunkID: "c15"},
		},
		Relations: []Relation{
			{From: "metric:operatsijnyj-prybutok", Rel: "has_value", To: "val:7-2", Source: "c15"},
		},
	}

	got, err := node(newNodeCtx(), batch)
	if err != nil {
		t.Fatalf("index_graph error with remapped relation: %v", err)
	}
	if got.NodesAdded != 2 {
		t.Errorf("NodesAdded = %d, want 2", got.NodesAdded)
	}
	n, ok := g.Node("metric:operatsijnyj-prybutok")
	if !ok {
		t.Fatal("canonical node not found in graph")
	}
	if len(n.Sources) != 2 || n.Sources[0] != "c4" || n.Sources[1] != "c15" {
		t.Errorf("Sources = %v, want [c4 c15]", n.Sources)
	}
}

// --- Вузол report ------------------------------------------------------------

// TestReport перевіряє, що report друкує статистику за рівнями (Parents/Children),
// розміри токенів (min/avg/max) та збережені цілими таблиці.
func TestReport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		batch    Batch
		contains []string
	}{
		{
			name:     "порожній вхід",
			batch:    Batch{},
			contains: []string{"Parents: 0", "Children: 0", "Tables: 0/0 preserved"},
		},
		{
			name: "батьки, діти та таблиці",
			batch: Batch{
				Document: Document{
					Blocks: []mdblocks.Block{
						{Kind: mdblocks.KindTable, Text: "| A |\n|---|\n| 1 |"},
					},
				},
				Chunks: []Chunk{
					{ID: "p1", ParentID: "", Level: 0, Kind: "heading", Text: "Section"},
					{ID: "c1", ParentID: "p1", Level: 2, Kind: "text", Text: "Hello world paragraph"},
					{ID: "c2", ParentID: "p1", Level: 2, Kind: "table", Text: "| A |\n|---|\n| 1 |"},
				},
			},
			contains: []string{"Parents: 1", "Children: 2", "Tables: 1/1 preserved", "min/avg/max"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := report(newNodeCtx(), tt.batch)
			if err != nil {
				t.Fatalf("report() error = %v", err)
			}
			for _, sub := range tt.contains {
				if !strings.Contains(got, sub) {
					t.Errorf("report() = %q; очікували підрядок %q", got, sub)
				}
			}
		})
	}
}

// --- Граф цілком ------------------------------------------------------------

// TestGraph_EarlyWin проганяє весь граф на тестовому документі.
func TestGraph_EarlyWin(t *testing.T) {
	t.Parallel()
	a, err := newGraph(fakeConverter{}, NewStores())
	if err != nil {
		t.Fatalf("newGraph: %v", err)
	}
	res, err := labrun.Run(context.Background(), a, fixtureMD)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(res.Final, "Parents:") || !strings.Contains(res.Final, "Tables:") {
		t.Errorf("фінальна відповідь = %q; очікували статистику Parents/Tables вузла report", res.Final)
	}
	// 7 вузлів після Start — 7 подій: жоден вузол не випав із ланцюжка.
	if got := len(res.Events); got != 7 {
		t.Errorf("подій = %d, очікували 7 (load … report)", got)
	}
}

// --- Контракт із ДЗ 6 --------------------------------------------------------

// TestChunkJSONContract: labs6 читає ваші чанки як JSON. Імена полів — це
// контракт між ДЗ 5 і ДЗ 6; якщо тест упав, ви перейменували поле.
func TestChunkJSONContract(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(Chunk{ID: "c", DocumentID: "d", ParentID: "p", Level: 2, Kind: "table", SectionPath: "s", Text: "t"})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"id"`, `"document_id"`, `"parent_id"`, `"level"`, `"kind"`, `"section_path"`, `"text"`} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("JSON чанка без поля %s: %s", key, raw)
		}
	}
}

// TestExportChunks_Day6Compatibility перевіряє, що експортований JSON успішно
// відповідає контракту labs6/internal/corpus: непорожній масив з унікальними id,
// document_id та text для кожного чанка.
func TestExportChunks_Day6Compatibility(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outPath := filepath.Join(dir, "chunks.json")

	chunks := []Chunk{
		{ID: "p1", DocumentID: "doc1", Level: 0, Kind: "heading", SectionPath: "1 Scope", Text: "1 Scope"},
		{ID: "c1", DocumentID: "doc1", ParentID: "p1", Level: 2, Kind: "text", SectionPath: "1 Scope", Text: "Sample paragraph text"},
		{ID: "c2", DocumentID: "doc1", ParentID: "p1", Level: 2, Kind: "table", SectionPath: "1 Scope", Text: "| A |\n|---|\n| 1 |"},
	}

	if err := exportChunks(outPath, chunks); err != nil {
		t.Fatalf("exportChunks error = %v", err)
	}

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read exported chunks: %v", err)
	}
	var loaded []Chunk
	if err := json.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if len(loaded) != len(chunks) {
		t.Fatalf("loaded chunks count = %d, want %d", len(loaded), len(chunks))
	}
	seen := make(map[string]bool)
	for i, c := range loaded {
		if c.ID == "" {
			t.Errorf("chunk #%d has no id", i)
		}
		if c.DocumentID == "" {
			t.Errorf("chunk %q has no document_id", c.ID)
		}
		if c.Text == "" {
			t.Errorf("chunk %q has no text", c.ID)
		}
		if seen[c.ID] {
			t.Errorf("duplicate chunk id %q", c.ID)
		}
		seen[c.ID] = true
	}
}

// TestAdvancedA1_VectorRetrieval виконує 5 контрольних запитів над індексом
// Annual Report і виводить топ-3 результати з оцінками та контекстом батька.
func TestAdvancedA1_VectorRetrieval(t *testing.T) {
	data, err := os.ReadFile("testdata/chunks.json")
	if err != nil {
		t.Skip("testdata/chunks.json не знайдено, пропуск A1 eval")
	}
	var chunks []Chunk
	if err := json.Unmarshal(data, &chunks); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}

	parents := make(map[string]Chunk)
	children := make(map[string]Chunk)
	idx := vecindex.New()

	for _, c := range chunks {
		if c.ParentID == "" {
			parents[c.ID] = c
		} else {
			children[c.ID] = c
			if err := idx.Add(c.ID, c.Text); err != nil {
				t.Fatalf("idx.Add(%q): %v", c.ID, err)
			}
		}
	}

	cases := []struct {
		query       string
		targetChunk string
		wantMaxRank int
	}{
		{query: "Чистий дохід від реалізації 2024 2025", targetChunk: "c4", wantMaxRank: 3},
		{query: "Операційний прибуток 2025", targetChunk: "c4", wantMaxRank: 2},
		{query: "Виконані перевезення тис рейсів 2025", targetChunk: "c12", wantMaxRank: 1},
		{query: "Пальне та енергоносії 2025", targetChunk: "c18", wantMaxRank: 1},
		{query: "Чистий дохід план 2026", targetChunk: "c29", wantMaxRank: 2},
	}

	for i, tc := range cases {
		hits := idx.Search(tc.query, 3)
		t.Logf("=== QUERY %d: %q ===", i+1, tc.query)
		if len(hits) == 0 {
			t.Errorf("query %q: 0 hits", tc.query)
			continue
		}
		foundRank := -1
		for rank, h := range hits {
			ch := children[h.ID]
			parent := parents[ch.ParentID]
			t.Logf("  #%d [score=%.4f] chunk=%s (kind=%s, section=%q, parent=%q):",
				rank+1, h.Score, ch.ID, ch.Kind, ch.SectionPath, parent.Text)
			t.Logf("     Text: %s", strings.ReplaceAll(ch.Text, "\n", " / "))
			if strings.HasSuffix(h.ID, ":"+tc.targetChunk) || h.ID == tc.targetChunk {
				foundRank = rank + 1
			}
		}
		if foundRank == -1 {
			t.Errorf("query %q: target chunk %s not found in top-3", tc.query, tc.targetChunk)
		} else if foundRank > tc.wantMaxRank {
			t.Errorf("query %q: target chunk %s rank = %d, want <= %d", tc.query, tc.targetChunk, foundRank, tc.wantMaxRank)
		}
	}
}

// --- Advanced A2: Entity Resolution & Manual Queue ---------------------------

type mockVecEmbedder struct {
	vecs map[string][]float32
}

func (m mockVecEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if v, ok := m.vecs[t]; ok {
			out[i] = v
		} else {
			out[i] = []float32{1, 0, 0}
		}
	}
	return out, nil
}

// TestEntityResolution_Thresholds перевіряє три діапазони оцінки:
// 1. score >= 0.95 + same type + confirmed alias -> canonicalize + злиття provenance
// 2. score >= 0.95 без confirmed alias -> manual_queue
// 3. 0.85 <= score < 0.95 -> manual_queue
// 4. score < 0.85 -> rejected
func TestEntityResolution_Thresholds(t *testing.T) {
	t.Parallel()

	// Вектори для контролю точної косинусної подібності:
	// base: [1, 0, 0]
	// v98 (cos = 0.98): [0.98, 0.198997, 0]
	// v90 (cos = 0.90): [0.90, 0.435889, 0]
	// v60 (cos = 0.60): [0.60, 0.80, 0]
	emb := mockVecEmbedder{
		vecs: map[string][]float32{
			"Base Metric":          {1.0, 0.0, 0.0},
			"Canonical Alias":      {0.98, 0.198997, 0.0},
			"Unconfirmed High":     {0.98, 0.198997, 0.0},
			"Borderline Candidate": {0.90, 0.435889, 0.0},
			"Distant Entity":       {0.60, 0.80, 0.0},
		},
	}

	aliases := map[string]string{
		"canonical-alias": "base-metric",
	}

	entities := []Entity{
		{ID: "m:base", Type: "Metric", Name: "Base Metric", SourceChunkID: "c-1"},
		{ID: "m:alias", Type: "Metric", Name: "Canonical Alias", SourceChunkID: "c-2"},
		{ID: "m:unconfirmed", Type: "Metric", Name: "Unconfirmed High", SourceChunkID: "c-3"},
		{ID: "m:borderline", Type: "Metric", Name: "Borderline Candidate", SourceChunkID: "c-4"},
		{ID: "m:distant", Type: "Metric", Name: "Distant Entity", SourceChunkID: "c-5"},
	}

	res, err := ResolveEntities(context.Background(), entities, emb, aliases)
	if err != nil {
		t.Fatalf("ResolveEntities: %v", err)
	}

	// 1. Canonicalize (Base Metric vs Canonical Alias)
	if len(res.Canonical) == 0 {
		t.Fatal("очікували щонайменше 1 canonicalize пару")
	}
	foundCanon := false
	for _, c := range res.Canonical {
		if c.Entity1.Name == "Base Metric" && c.Entity2.Name == "Canonical Alias" {
			foundCanon = true
			if c.Action != "canonicalize" {
				t.Errorf("action = %q, want canonicalize", c.Action)
			}
			if c.Score < 0.95 {
				t.Errorf("score = %f, want >= 0.95", c.Score)
			}
		}
	}
	if !foundCanon {
		t.Errorf("не знайдено очікувану canonicalize пару")
	}

	// Перевірка provenance merge: SourceChunkID має містити і c-1, і c-2
	foundMergedBase := false
	for _, e := range res.Entities {
		if e.Name == "Base Metric" {
			foundMergedBase = true
			if !strings.Contains(e.SourceChunkID, "c-1") || !strings.Contains(e.SourceChunkID, "c-2") {
				t.Errorf("provenance merge failed: SourceChunkID = %q, want c-1 and c-2", e.SourceChunkID)
			}
		}
		if e.Name == "Canonical Alias" {
			t.Errorf("Canonical Alias не повинен бути у фінальному списку entities після canonicalize")
		}
	}
	if !foundMergedBase {
		t.Errorf("Base Metric не знайдено у списку entities після злиття")
	}

	// 2. Manual Queue (Unconfirmed High: score >= 0.95 але без alias, та Borderline: 0.85 <= score < 0.95)
	if len(res.ManualQueue) == 0 {
		t.Fatal("очікували елементи у ManualQueue")
	}
	foundUnconfirmed := false
	foundBorderline := false
	for _, mq := range res.ManualQueue {
		if mq.Entity1.Name == "Base Metric" && mq.Entity2.Name == "Unconfirmed High" {
			foundUnconfirmed = true
			if mq.Action != "manual_queue" {
				t.Errorf("action = %q, want manual_queue", mq.Action)
			}
			if mq.Score < 0.95 {
				t.Errorf("score = %f, want >= 0.95", mq.Score)
			}
		}
		if mq.Entity1.Name == "Base Metric" && mq.Entity2.Name == "Borderline Candidate" {
			foundBorderline = true
			if mq.Action != "manual_queue" {
				t.Errorf("action = %q, want manual_queue", mq.Action)
			}
			if mq.Score < 0.85 || mq.Score >= 0.95 {
				t.Errorf("score = %f, want in [0.85, 0.95)", mq.Score)
			}
		}
	}
	if !foundUnconfirmed {
		t.Errorf("не знайдено Unconfirmed High у ManualQueue")
	}
	if !foundBorderline {
		t.Errorf("не знайдено Borderline Candidate у ManualQueue")
	}

	// 3. Rejected (Base Metric vs Distant Entity)
	foundRejected := false
	for _, rj := range res.Rejected {
		if rj.Entity1.Name == "Base Metric" && rj.Entity2.Name == "Distant Entity" {
			foundRejected = true
			if rj.Action != "rejected" {
				t.Errorf("action = %q, want rejected", rj.Action)
			}
			if rj.Score >= 0.85 {
				t.Errorf("score = %f, want < 0.85", rj.Score)
			}
		}
	}
	if !foundRejected {
		t.Errorf("не знайдено Distant Entity у Rejected")
	}

	// 4. Перевірка SaveMergeQueue
	tmpFile := filepath.Join(t.TempDir(), "test_merge_queue.jsonl")
	if err := SaveMergeQueue(tmpFile, res.ManualQueue); err != nil {
		t.Fatalf("SaveMergeQueue failed: %v", err)
	}
	content, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Fatalf("read test_merge_queue.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) != len(res.ManualQueue) {
		t.Errorf("кількість рядків у JSONL = %d, want %d", len(lines), len(res.ManualQueue))
	}
	for i, l := range lines {
		var mc MergeCandidate
		if err := json.Unmarshal([]byte(l), &mc); err != nil {
			t.Errorf("рядок #%d не є валідним JSON: %v", i, err)
		}
	}
}

// TestAdvancedA2_GenerateMergeQueue виконує entity resolution на сутностях річного звіту
// із додаванням контрольних варіантів назв метрик і записує merge_queue.jsonl.
func TestAdvancedA2_GenerateMergeQueue(t *testing.T) {
	data, err := os.ReadFile("testdata/chunks.json")
	if err != nil {
		t.Skip("testdata/chunks.json не знайдено, пропуск генерації черги")
	}
	var chunks []Chunk
	if err := json.Unmarshal(data, &chunks); err != nil {
		t.Fatalf("json unmarshal: %v", err)
	}

	batch, err := extractEntities(newNodeCtx(), Batch{Chunks: chunks})
	if err != nil {
		t.Fatalf("extractEntities: %v", err)
	}
	if len(batch.Entities) == 0 {
		t.Fatal("не витягнуто жодної сутності з chunks.json")
	}

	// Додаємо контрольні варіанти відомих метрик для демонстрації resolution
	controlledEntities := append(batch.Entities,
		Entity{
			ID:            "metric:operatsijnyj-prybutok-ebit",
			Type:          "Metric",
			Name:          "Операційний прибуток (EBIT)",
			SourceChunkID: "controlled-alias-1",
		},
		Entity{
			ID:            "metric:chystyj-prybutok",
			Type:          "Metric",
			Name:          "Чистий прибуток",
			SourceChunkID: "controlled-cand-1",
		},
		Entity{
			ID:            "metric:chystyj-dohid-kompanii",
			Type:          "Metric",
			Name:          "Чистий дохід компанії",
			SourceChunkID: "controlled-cand-2",
		},
	)

	aliases := map[string]string{
		"operatsijnyj-prybutok-ebit": "operatsijnyj-prybutok",
		"chystyj-dohid-kompanii":     "chystyj-dohid-vid-realizatsii",
		"операційний-прибуток-ebit":  "операційний-прибуток",
		"чистий-дохід-компанії":      "чистий-дохід-від-реалізації",
	}

	res, err := ResolveEntities(context.Background(), controlledEntities, embed.New(), aliases)
	if err != nil {
		t.Fatalf("ResolveEntities: %v", err)
	}

	t.Logf("A2 Resolution Results: Total Entities=%d, Canonical=%d, ManualQueue=%d, Rejected=%d",
		len(res.Entities), len(res.Canonical), len(res.ManualQueue), len(res.Rejected))

	for _, c := range res.Canonical {
		t.Logf("  Canonical: %q <-> %q (score=%.4f): %s", c.Entity1.Name, c.Entity2.Name, c.Score, c.Reason)
	}
	for _, m := range res.ManualQueue {
		t.Logf("  Manual Queue: %q <-> %q (score=%.4f): %s", m.Entity1.Name, m.Entity2.Name, m.Score, m.Reason)
	}

	if len(res.Canonical) == 0 {
		t.Errorf("expected Canonical > 0, got 0")
	}
	if len(res.ManualQueue) == 0 {
		t.Errorf("expected ManualQueue > 0, got 0")
	}

	// Зберігаємо у TempDir для захисту від мутації робочої теки під час go test ./...
	outPath := filepath.Join(t.TempDir(), "merge_queue.jsonl")
	if os.Getenv("GENERATE_QUEUE") == "1" {
		outPath = "merge_queue.jsonl"
	}
	if err := SaveMergeQueue(outPath, res.ManualQueue); err != nil {
		t.Fatalf("SaveMergeQueue: %v", err)
	}
}

// TestNaiveBaseline_TableSplitVerification програмно перевіряє твердження з README
// щодо розриву таблиць при наївному розбитті (вікно 200 слів, перекриття 40 слів):
//  1. Загальний обсяг слів документу (891 слово) розбивається на 6 вікон.
//  2. Вікно 0 (слова 0..200) закінчується прямо на першому рядку Таблиці 1 ("| Автомобільні"),
//     відтинаючи значення та решту рядків.
//  3. Вікно 2 (слова 320..520) починається з рядка даних Таблиці 3 без заголовків колонок.
//  4. chunkeval.Preserved повертає менше 8 цілих таблиць через розриви.
func TestNaiveBaseline_TableSplitVerification(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/chunks.json")
	if err != nil {
		t.Fatalf("read testdata/chunks.json: %v", err)
	}
	var chunks []Chunk
	if err := json.Unmarshal(data, &chunks); err != nil {
		t.Fatalf("unmarshal chunks: %v", err)
	}

	var texts []string
	var docTableTexts []string
	for _, c := range chunks {
		texts = append(texts, c.Text)
		if c.Kind == "table" {
			docTableTexts = append(docTableTexts, c.Text)
		}
	}
	fullText := strings.Join(texts, "\n\n")
	words := strings.Fields(fullText)
	if len(words) != 891 {
		t.Errorf("total words = %d, want 891", len(words))
	}

	windows := chunkeval.NaiveWindows(fullText, 200, 40)
	if len(windows) != 6 {
		t.Fatalf("windows count = %d, want 6", len(windows))
	}

	// Перевірка Вікна 0: закінчується на слові "Автомобільні" всередині Таблиці 1
	if !strings.HasSuffix(windows[0], "Автомобільні") {
		t.Errorf("window 0 want suffix 'Автомобільні', got: %q", windows[0][len(windows[0])-50:])
	}

	// Перевірка Вікна 2: починається з даних Таблиці 3 без шапки
	if !strings.Contains(windows[2], "Оброблені складські замовлення, тис.") {
		t.Errorf("window 2 does not contain expected row of Table 3")
	}
	if strings.Contains(windows[2], "| Показник | 2024 | 2025 |") {
		t.Errorf("window 2 unexpectedly contains Table 3 column headers")
	}

	// Перевірка збереження: наївні вікна розривають таблиці (Preserved < 8)
	preserved := chunkeval.Preserved(docTableTexts, windows)
	if preserved >= len(docTableTexts) {
		t.Errorf("naive windows unexpectedly preserved all tables (%d/%d)", preserved, len(docTableTexts))
	}
}
