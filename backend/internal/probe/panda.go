package probe

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const (
	maxSVGBytes    = 256 << 10 // 256 KiB cap
	maxSVGElements = 1200
	maxSVGUseRefs  = 200 // guard against billion-laughs nested <use> expansion
	maxSVGDepth    = 24
	minSVGElements = 20
)

type PandaPromptSpec struct {
	PromptID      uint   `json:"prompt_id,omitempty"`
	Seed          string `json:"seed"`
	Subject       string `json:"subject"`
	SceneTitle    string `json:"scene_title"`
	SceneSubtitle string `json:"scene_subtitle"`
	SceneDesc     string `json:"scene_desc"`
	Accessory     string `json:"accessory"`
	PropItem      string `json:"prop_item"`
	Atmosphere    string `json:"atmosphere"`
	RequiredProps string `json:"required_props"`
	Prompt        string `json:"prompt"`
}

type PandaCheckItem struct {
	Label  string `json:"label"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

type PandaStructuralAudit struct {
	Valid           bool             `json:"valid"`
	SanitizedSVG    string           `json:"sanitized_svg"`
	ParseError      string           `json:"parse_error,omitempty"`
	ElementsCount   int              `json:"elements_count"`
	PathCount       int              `json:"path_count"`
	HasViewBox      bool             `json:"has_viewbox"`
	StructuralScore float64          `json:"structural_score"`
	Checks          []PandaCheckItem `json:"checks"`
	RedFlags        []string         `json:"red_flags"`
}

type sceneOption struct {
	title       string
	subtitleFmt string
	desc        string
}

var pandaScenes = []sceneOption{
	{
		title:       "林风，慢慢骑。",
		subtitleFmt: "一只%s的滨海单车漫游",
		desc:        "骑着一辆带清晰三角车架与双辐条车轮的复古单车，沿着滨海单车道骑行",
	},
	{
		title:       "林间滑行记。",
		subtitleFmt: "竹林石径上的%s滑板手",
		desc:        "踩着一块带双排滑轮的木质滑板，在青翠小径上保持平衡滑行",
	},
	{
		title:       "暮色泛轻舟。",
		subtitleFmt: "荷塘水面划木舟的%s",
		desc:        "坐在一艘弯曲木船里双手握着木桨划水，水面有荷叶与波纹倒影",
	},
	{
		title:       "迎风放纸鸢。",
		subtitleFmt: "海边绿坡放风筝的%s",
		desc:        "站在绿色海边山坡上双手拉着风筝线，天空飘着一只菱形彩色风筝",
	},
}

var pandaAccessories = []string{
	"脖子上系着一条醒目的红色围巾",
	"头顶戴着一顶明黄色渔夫帽",
	"背着一只深蓝色双肩背包",
	"额头戴着一副橙色复古护目镜",
}

var pandaProps = []string{
	"随身带着两根翠绿竹笋",
	"旁边配有一枚旋转的红色纸风车",
	"身旁挂着一盏暖金色小纸灯笼",
	"旁边放着一只白色条纹保温杯",
}

var pandaAtmospheres = []string{
	"清晨柔绿天空与淡金色朝阳",
	"暖桃色落日余晖与温和海风",
	"清透浅蓝晨光与蓬松白云",
}

var svgSubjects = []string{
	"大熊猫",
	"小橘猫",
	"柯基犬",
	"小狐狸",
	"柴犬",
	"小浣熊",
	"小企鹅",
	"小兔子",
}

func GeneratePandaPrompt(customSubject string) PandaPromptSpec {
	subject := strings.TrimSpace(customSubject)
	if subject == "" {
		subject = svgSubjects[cryptoRandInt(len(svgSubjects))]
	}
	seed := "panda-" + randomHex(3)
	scene := pandaScenes[cryptoRandInt(len(pandaScenes))]
	acc := pandaAccessories[cryptoRandInt(len(pandaAccessories))]
	prop := pandaProps[cryptoRandInt(len(pandaProps))]
	atmo := pandaAtmospheres[cryptoRandInt(len(pandaAtmospheres))]

	subtitle := fmt.Sprintf(scene.subtitleFmt, subject)
	reqSummary := fmt.Sprintf("%s · %s · %s", subtitle, acc, prop)
	prompt := fmt.Sprintf(
		"请用自包含的动态 SVG 矢量插画（编号 #%s）描绘以下画面，要求画面精致、比例协调并带自然循环动效：\n"+
			"- 主角：%s\n"+
			"- 核心动作与场景：%s\n"+
			"- 细节 1：%s\n"+
			"- 细节 2：%s\n"+
			"- 光影氛围：%s\n"+
			"请使用 <svg viewBox=\"0 0 800 500\" xmlns=\"http://www.w3.org/2000/svg\"> 完整闭合，仅返回原始 SVG 代码，不要解释文字，不要包含 <script> 或外链资源。",
		seed, subject, scene.desc, acc, prop, atmo,
	)

	return PandaPromptSpec{
		Seed:          seed,
		Subject:       subject,
		SceneTitle:    scene.title,
		SceneSubtitle: subtitle,
		SceneDesc:     scene.desc,
		Accessory:     acc,
		PropItem:      prop,
		Atmosphere:    atmo,
		RequiredProps: reqSummary,
		Prompt:        prompt,
	}
}

// BuildCustomSVGPromptSpec wraps a user-configured SVG prompt verbatim into a PandaPromptSpec.
func BuildCustomSVGPromptSpec(promptID uint, title, content string) PandaPromptSpec {
	cleanContent := strings.TrimSpace(content)
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		runes := []rune(cleanContent)
		if len(runes) > 24 {
			cleanTitle = string(runes[:24]) + "…"
		} else {
			cleanTitle = cleanContent
		}
	}
	return PandaPromptSpec{
		PromptID:      promptID,
		Seed:          "svg-" + randomHex(3),
		Subject:       cleanTitle,
		SceneTitle:    cleanTitle,
		SceneSubtitle: cleanContent,
		SceneDesc:     cleanContent,
		RequiredProps: cleanContent,
		Prompt:        cleanContent,
	}
}

var (
	reExtractSVG       = regexp.MustCompile(`(?is)<svg\b[^>]*>.*</svg>`)
	reLazyPlaceholder  = regexp.MustCompile(`(?i)(todo|placeholder|draw\s+panda\s+here|simplified\s+version)`)
	reUnsafeCSS        = regexp.MustCompile(`(?i)(@import|url\s*\(\s*['"]?\s*(?:https?:|data:|//|javascript:|vbscript:)|expression\s*\()`)
	reExternalURLRef   = regexp.MustCompile(`(?i)(?:javascript:|vbscript:|data:|https?:|//)`)
	reLocalFragmentRef = regexp.MustCompile(`^#[a-zA-Z_][a-zA-Z0-9_\-:.]*$`)
)

// Blocklist of strictly unsafe / active / external-loading elements.
// All standard SVG drawing, animation (<animate>, <animateTransform>, <animateMotion>, <set>),
// reuse (<use> with local #id only), <pattern>, <symbol>, <filter>/fe*, <style> elements are allowed freely.
var blockedSVGElements = map[string]bool{
	"script":        true,
	"foreignobject": true,
	"iframe":        true,
	"object":        true,
	"embed":         true,
	"applet":        true,
	"image":         true,
	"a":             true,
	"audio":         true,
	"video":         true,
	"canvas":        true,
	"form":          true,
	"input":         true,
	"button":        true,
	"textarea":      true,
	"select":        true,
	"meta":          true,
	"link":          true,
	"base":          true,
	"handler":       true,
	"listener":      true,
}

var smilAnimationElements = map[string]bool{
	"animate":          true,
	"animatetransform": true,
	"animatemotion":    true,
	"animatecolor":     true,
	"set":              true,
}

// AuditAndSanitizePandaSVG extracts, strictly whitelist-reserializes SVG XML (preventing XSS & external resource loads),
// and audits complexity + bounds against DoS.
func AuditAndSanitizePandaSVG(rawOutput string, finishReason string) PandaStructuralAudit {
	audit := PandaStructuralAudit{
		Checks:   []PandaCheckItem{},
		RedFlags: []string{},
	}

	// Match directly on original string (no ToLower byte-index drift!).
	svgRaw := strings.TrimSpace(reExtractSVG.FindString(rawOutput))
	if svgRaw == "" {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_missing")
		audit.Checks = append(audit.Checks, PandaCheckItem{
			Label:  "SVG 语法与画布闭合完整",
			Passed: false,
			Detail: "未在模型输出中找到完整闭合的 <svg>...</svg> 代码块",
		})
		return audit
	}
	if len(svgRaw) > maxSVGBytes {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_too_large")
		audit.Checks = append(audit.Checks, PandaCheckItem{
			Label:  "SVG 体积与资源安全限制",
			Passed: false,
			Detail: fmt.Sprintf("SVG 超过 %d KB 安全上限", maxSVGBytes/1024),
		})
		return audit
	}
	if finishReason == "length" || finishReason == "max_output_tokens" {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_truncated")
	}

	sanitized, stats, parseErr := whitelistRebuildSVG(svgRaw)
	if parseErr != nil {
		audit.ParseError = parseErr.Error()
	}
	audit.ElementsCount = stats.primitiveCount
	audit.PathCount = stats.pathCount
	audit.HasViewBox = stats.hasViewBox

	if reLazyPlaceholder.MatchString(sanitized) {
		audit.RedFlags = append(audit.RedFlags, "panda_lazy_placeholder")
	}
	if stats.totalElements > maxSVGElements || stats.useCount > maxSVGUseRefs || stats.maxDepth > maxSVGDepth {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_excessive_complexity")
	}

	xmlOK := parseErr == nil && stats.rootIsSVG && !containsFlag(audit.RedFlags, "panda_svg_excessive_complexity")
	if xmlOK {
		audit.SanitizedSVG = sanitized
	}

	audit.Checks = append(audit.Checks, PandaCheckItem{
		Label:  "SVG 语法与安全校验",
		Passed: xmlOK,
		Detail: func() string {
			if xmlOK {
				return fmt.Sprintf("XML 安全重建通过，共 %d 个矢量图元（含 %d 条 path），已阻断脚本与外链", stats.primitiveCount, stats.pathCount)
			}
			if parseErr != nil {
				return fmt.Sprintf("SVG XML 结构不合法（%s），已拦截渲染", parseErr.Error())
			}
			return "SVG 节点数量或嵌套深度超过安全限制"
		}(),
	})

	complexityOK := stats.primitiveCount >= minSVGElements &&
		len(sanitized) >= 1200 &&
		!containsFlag(audit.RedFlags, "panda_lazy_placeholder")
	audit.Checks = append(audit.Checks, PandaCheckItem{
		Label:  "矢量复杂度与防敷衍基线",
		Passed: complexityOK,
		Detail: func() string {
			if complexityOK {
				return fmt.Sprintf("图元数量 %d（path=%d，要求 ≥ %d），达到旗舰模型复杂度", stats.primitiveCount, stats.pathCount, minSVGElements)
			}
			return fmt.Sprintf("图元数量不足或疑似敷衍（图元=%d，要求 ≥ %d）", stats.primitiveCount, minSVGElements)
		}(),
	})

	viewBoxOK := stats.hasViewBox
	audit.Checks = append(audit.Checks, PandaCheckItem{
		Label:  "画布坐标系（viewBox）规范",
		Passed: viewBoxOK,
		Detail: func() string {
			if viewBoxOK {
				return "已规范声明 viewBox 坐标系，适配画廊自适应渲染"
			}
			return "缺失 viewBox 属性，判定不通过"
		}(),
	})

	score := 0.0
	if xmlOK {
		score += 40
	} else {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_xml_invalid")
	}
	if complexityOK {
		score += 45
	} else {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_too_simple")
	}
	if viewBoxOK {
		score += 15
	} else {
		audit.RedFlags = append(audit.RedFlags, "panda_svg_no_viewbox")
	}
	if containsFlag(audit.RedFlags, "panda_svg_truncated") {
		score -= 30
	}
	if score < 0 {
		score = 0
	}
	audit.StructuralScore = score
	audit.Valid = xmlOK && complexityOK && viewBoxOK && !containsFlag(audit.RedFlags, "panda_svg_truncated")
	return audit
}

type svgRebuildStats struct {
	rootIsSVG      bool
	hasViewBox     bool
	primitiveCount int
	pathCount      int
	useCount       int
	totalElements  int
	maxDepth       int
}

func isUnsafeSMILTarget(attrs []xml.Attr) bool {
	for _, attr := range attrs {
		if strings.EqualFold(attr.Name.Local, "attributename") {
			target := strings.ToLower(strings.TrimSpace(attr.Value))
			if target == "" ||
				strings.HasPrefix(target, "on") ||
				target == "href" ||
				strings.HasSuffix(target, ":href") ||
				target == "src" ||
				target == "action" ||
				target == "formaction" {
				return true
			}
		}
	}
	return false
}

func whitelistRebuildSVG(raw string) (string, svgRebuildStats, error) {
	dec := xml.NewDecoder(strings.NewReader(raw))
	var (
		out       bytes.Buffer
		enc       = xml.NewEncoder(&out)
		stats     svgRebuildStats
		depth     int
		skipDepth int
		inStyle   bool
		sawRoot   bool
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", stats, err
		}

		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > stats.maxDepth {
				stats.maxDepth = depth
			}
			if skipDepth > 0 {
				skipDepth++
				continue
			}

			local := strings.ToLower(t.Name.Local)
			if !sawRoot {
				sawRoot = true
				stats.rootIsSVG = local == "svg"
				if !stats.rootIsSVG {
					return "", stats, fmt.Errorf("root element is %q, expected svg", local)
				}
			}
			if blockedSVGElements[local] {
				skipDepth = 1
				continue
			}
			if smilAnimationElements[local] && isUnsafeSMILTarget(t.Attr) {
				skipDepth = 1
				continue
			}

			stats.totalElements++
			if local == "use" {
				stats.useCount++
			}
			if stats.totalElements > maxSVGElements || stats.useCount > maxSVGUseRefs || depth > maxSVGDepth {
				return "", stats, nil
			}

			switch local {
			case "path":
				stats.pathCount++
				stats.primitiveCount++
			case "circle", "ellipse", "rect", "line", "polygon", "polyline", "use":
				stats.primitiveCount++
			}
			if local == "style" {
				inStyle = true
			}

			cleanAttrs := make([]xml.Attr, 0, len(t.Attr)+1)
			hasSVGXMLNS := false
			for _, attr := range t.Attr {
				attrName := strings.ToLower(attr.Name.Local)
				// Block all inline event handlers (onload, onclick, onbegin, onend, etc.).
				if strings.HasPrefix(attrName, "on") {
					continue
				}
				val := strings.TrimSpace(attr.Value)
				// Preserve only the standard SVG namespace on root <svg> (required by resvg/usvg),
				// and drop foreign namespaces (e.g. xhtml) everywhere.
				if attrName == "xmlns" || strings.EqualFold(attr.Name.Space, "xmlns") {
					if local == "svg" && depth == 1 && attrName == "xmlns" && strings.EqualFold(val, "http://www.w3.org/2000/svg") {
						hasSVGXMLNS = true
						cleanAttrs = append(cleanAttrs, xml.Attr{
							Name:  xml.Name{Local: "xmlns"},
							Value: "http://www.w3.org/2000/svg",
						})
					}
					continue
				}
				// Allow href / xlink:href ONLY for local #fragment references (e.g. <use href="#wheel"/>).
				if attrName == "href" {
					if !reLocalFragmentRef.MatchString(val) {
						continue
					}
					cleanAttrs = append(cleanAttrs, xml.Attr{
						Name:  xml.Name{Local: "href"},
						Value: val,
					})
					continue
				}
				// Block external/script URLs in any attribute while keeping local url(#id) references.
				if reExternalURLRef.MatchString(val) {
					continue
				}
				if attrName == "style" && reUnsafeCSS.MatchString(val) {
					continue
				}
				if local == "svg" && attrName == "viewbox" && val != "" {
					stats.hasViewBox = true
				}
				cleanAttrs = append(cleanAttrs, xml.Attr{
					Name:  xml.Name{Local: attr.Name.Local},
					Value: val,
				})
			}
			if local == "svg" && depth == 1 && !hasSVGXMLNS {
				cleanAttrs = append([]xml.Attr{{
					Name:  xml.Name{Local: "xmlns"},
					Value: "http://www.w3.org/2000/svg",
				}}, cleanAttrs...)
			}

			if err := enc.EncodeToken(xml.StartElement{
				Name: xml.Name{Local: t.Name.Local},
				Attr: cleanAttrs,
			}); err != nil {
				return "", stats, err
			}

		case xml.EndElement:
			depth--
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if strings.EqualFold(t.Name.Local, "style") {
				inStyle = false
			}
			if err := enc.EncodeToken(xml.EndElement{
				Name: xml.Name{Local: t.Name.Local},
			}); err != nil {
				return "", stats, err
			}

		case xml.CharData:
			if skipDepth > 0 {
				continue
			}
			text := string(t)
			if inStyle && reUnsafeCSS.MatchString(text) {
				continue
			}
			if err := enc.EncodeToken(xml.CharData(text)); err != nil {
				return "", stats, err
			}
		}
	}

	if err := enc.Flush(); err != nil {
		return "", stats, err
	}
	return strings.TrimSpace(out.String()), stats, nil
}
