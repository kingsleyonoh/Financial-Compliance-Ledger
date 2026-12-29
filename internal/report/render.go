package report

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kingsleyonoh/Financial-Compliance-Ledger/internal/domain"
)

const pdfConvertTimeout = 60 * time.Second

//go:embed templates/*.html
var templateFS embed.FS

// templateMap maps report types to template file names.
var templateMap = map[string]string{
	domain.ReportTypeDailySummary:      "templates/daily_summary.html",
	domain.ReportTypeMonthlyAudit:      "templates/monthly_audit.html",
	domain.ReportTypeDiscrepancyDetail: "templates/discrepancy_detail.html",
	domain.ReportTypeCustom:            "templates/daily_summary.html",
}

// templateFuncs provides helper functions for templates.
var templateFuncs = template.FuncMap{
	"formatNumber": formatNumber,
	"upper":        strings.ToUpper,
}

var (
	templatesOnce  sync.Once
	parsedTemplates map[string]*template.Template
	templatesErr   error
)

// loadTemplates parses all embedded HTML templates once and caches them
// for concurrent reuse across report generations.
func loadTemplates() (map[string]*template.Template, error) {
	templatesOnce.Do(func() {
		parsedTemplates = make(map[string]*template.Template, len(templateMap))
		byFile := make(map[string]*template.Template, len(templateMap))
		for reportType, tmplFile := range templateMap {
			if existing, ok := byFile[tmplFile]; ok {
				parsedTemplates[reportType] = existing
				continue
			}
			tmpl, err := template.New(filepath.Base(tmplFile)).
				Funcs(templateFuncs).
				ParseFS(templateFS, tmplFile)
			if err != nil {
				templatesErr = fmt.Errorf("parse template %s: %w", tmplFile, err)
				return
			}
			byFile[tmplFile] = tmpl
			parsedTemplates[reportType] = tmpl
		}
	})
	return parsedTemplates, templatesErr
}

// renderTemplate renders the appropriate cached HTML template for the given
// report type into the provided writer.
func renderTemplate(w io.Writer, reportType string, data *ReportData) error {
	tmpls, err := loadTemplates()
	if err != nil {
		return err
	}
	tmpl, ok := tmpls[reportType]
	if !ok {
		return fmt.Errorf("unknown report type: %s", reportType)
	}

	if err := tmpl.Execute(w, data); err != nil {
		return fmt.Errorf("execute template %s: %w", reportType, err)
	}
	return nil
}

// saveReportFile writes content to disk at {storagePath}/{tenantID}/{reportID}{ext}.
// Creates the tenant directory if it does not exist. Returns the file path
// and file size.
func saveReportFile(
	storagePath, tenantID, reportID string,
	content []byte, ext string,
) (string, int64, error) {
	dir := filepath.Join(storagePath, tenantID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", 0, fmt.Errorf("create report directory: %w", err)
	}

	fileName := reportID + ext
	filePath := filepath.Join(dir, fileName)

	if err := os.WriteFile(filePath, content, 0o644); err != nil {
		return "", 0, fmt.Errorf("write report file: %w", err)
	}

	return filePath, int64(len(content)), nil
}

// checkWkhtmltopdfAvailable returns true if wkhtmltopdf is installed and
// accessible on the system PATH.
func checkWkhtmltopdfAvailable() bool {
	_, err := exec.LookPath("wkhtmltopdf")
	return err == nil
}

// convertHTMLToPDF converts an HTML file to PDF using wkhtmltopdf with
// context timeout propagation and local file access disabled.
func convertHTMLToPDF(ctx context.Context, htmlPath, pdfPath string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, pdfConvertTimeout)
	defer cancel()

	cmd := exec.CommandContext(
		cmdCtx,
		"wkhtmltopdf",
		"--quiet",
		"--disable-local-file-access",
		htmlPath,
		pdfPath,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("wkhtmltopdf: %w: %s", err, string(output))
	}
	return nil
}

// formatNumber formats an integer with comma separators (e.g., 10000 -> "10,000").
func formatNumber(n int) string {
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}

	var result []byte
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			result = append(result, ',')
		}
		result = append(result, byte(c))
	}
	return string(result)
}
