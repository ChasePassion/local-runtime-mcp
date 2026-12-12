package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const renderPDF = `import pymupdf as pdf,sys
doc=pdf.open(sys.argv[1])
pages=list(map(int,sys.argv[2].split("-")))
if not 1<=pages[0]<=pages[-1]<=len(doc) or pages[-1]-pages[0]>=8: raise ValueError("select 1-8 valid pages, total %d"%len(doc))
text=[]
pics=[]
for n in range(pages[0],pages[-1]+1):
 page=doc[n-1]
 text.append("Page %d/%d\n%s"%(n,len(doc),page.get_text()[:12000]))
 scale=min(2,1200/max(page.rect.width,page.rect.height))
 pics.append(page.get_pixmap(matrix=pdf.Matrix(scale,scale),colorspace=pdf.csRGB,alpha=False))
width=max(p.width for p in pics)
out=pdf.Pixmap(pdf.csRGB,(0,0,width,sum(p.height for p in pics)),False)
out.clear_with(255)
y=0
for p in pics:
 p.set_origin(0,y)
 out.copy(p,p.irect)
 y+=p.height
sys.stdout.buffer.write(out.tobytes("jpg"))
sys.stderr.buffer.write("\n".join(text).encode("utf8"))`

var pageSpec = regexp.MustCompile(`^[1-9][0-9]*(-[1-9][0-9]*)?$`)

func readMedia(ctx context.Context, p string, in codingReadInput) *mcp.CallToolResult {
	ext := strings.ToLower(filepath.Ext(p))
	switch ext {
	case ".pdf", ".mp4", ".mkv", ".webm", ".mov", ".avi", ".m4v":
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	var details bytes.Buffer
	var desc string
	if ext == ".pdf" {
		pages := in.Pages
		if pages == "" {
			pages = "1"
		}
		if !pageSpec.MatchString(pages) {
			return codingResult("", errors.New("pages must be a page or range such as 1-3"))
		}
		cmd = exec.CommandContext(ctx, "python", "-I", "-c", renderPDF, p, pages)
	} else {
		probe, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-show_entries", "format=duration", "-of", "json", p).Output()
		if err != nil {
			return codingResult("", fmt.Errorf("ffprobe: %w", err))
		}
		var meta struct{ Format struct{ Duration string } }
		json.Unmarshal(probe, &meta)
		duration, _ := strconv.ParseFloat(meta.Format.Duration, 64)
		start, end, n := in.StartSec, in.EndSec, in.Frames
		if end == 0 {
			end = duration
		}
		if n == 0 {
			n = 6
		}
		if start < 0 || end <= start || end > duration || n < 1 || n > 12 {
			return codingResult("", fmt.Errorf("select 1-12 frames within 0..%.3f seconds", duration))
		}
		step := (end - start) / float64(n)
		desc = fmt.Sprintf("Duration %.3fs. %d frames in row order from %.3fs every %.3fs", duration, n, start, step)
		args := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
		var graph strings.Builder
		for i := 0; i < n; i++ {
			args = append(args, "-ss", fmt.Sprintf("%.6f", start+float64(i)*step), "-i", p)
			fmt.Fprintf(&graph, "[%d:v]trim=end_frame=1,setpts=PTS-STARTPTS,scale=480:300:force_original_aspect_ratio=decrease,pad=480:300:(ow-iw)/2:(oh-ih)/2,setsar=1[v%d];", i, i)
		}
		for i := 0; i < n; i++ {
			fmt.Fprintf(&graph, "[v%d]", i)
		}
		if n == 1 {
			graph.WriteString("null")
		} else {
			fmt.Fprintf(&graph, "xstack=inputs=%d:layout=", n)
			for i := 0; i < n; i++ {
				if i > 0 {
					graph.WriteString("|")
				}
				fmt.Fprintf(&graph, "%d_%d", (i%3)*480, (i/3)*300)
			}
			graph.WriteString(":fill=black")
		}
		args = append(args, "-filter_complex", graph.String(), "-frames:v", "1", "-q:v", "3", "-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1")
		cmd = exec.CommandContext(ctx, "ffmpeg", args...)
	}
	cmd.Stderr = &details
	data, err := cmd.Output()
	if ctx.Err() != nil {
		return codingResult("", ctx.Err())
	}
	if err != nil || len(data) == 0 {
		return codingResult("", fmt.Errorf("media read: %v %.600s", err, details.String()))
	}
	if ext == ".pdf" {
		desc = details.String()
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{MIMEType: "image/jpeg", Data: data}, &mcp.TextContent{Text: desc}}}
}
