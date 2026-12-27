package edc

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

func init() {
	richDetailRenderers["dns.compare"] = func(result Result, width int) []string { return richDNSAnswers(result, "rows", width) }
	richDetailRenderers["dns.lookup"] = func(result Result, width int) []string { return richDNSAnswers(result, "answers", width) }
	richSummaryRenderers["dns.lookup"] = richDNSLookupSummary
}

// richDNSLookupSummary는 화살표 뒤의 주소만 칠한다. 조회한 이름이나 DNS 서버도 같은 IP일 수 있다.
func richDNSLookupSummary(result Result, summary string) string {
	data, err := json.Marshal(result.Metrics["addresses"])
	if err != nil {
		return summary
	}
	var addresses []string
	if json.Unmarshal(data, &addresses) != nil || len(addresses) == 0 {
		return summary
	}
	joined := strings.Join(addresses, ", ")
	head, tail, found := strings.Cut(summary, " → ")
	if !found {
		return strings.Replace(summary, joined, richDNSAddresses(joined), 1)
	}
	return head + " → " + strings.Replace(tail, joined, richDNSAddresses(joined), 1)
}

func richDNSAddresses(line string) string {
	values := strings.Split(line, ",")
	for index, value := range values {
		address := strings.TrimLeft(value, " ")
		values[index] = value[:len(value)-len(address)] + richPaint(address, richCyan, false)
	}
	return strings.Join(values, ",")
}

type dnsAnswerGroup struct {
	label string
	// plain은 주소가 아닌 답이라 색을 입히지 않는다.
	plain  bool
	values [][]string
	same   bool
}

func dnsAnswerGroups(rows []dnsCompareRow) []dnsAnswerGroup {
	records := []struct {
		label    string
		optional bool
		read     func(dnsCompareRow) []string
	}{
		{"IPv4 (A)", false, func(row dnsCompareRow) []string { return row.IPv4 }},
		{"IPv6 (AAAA)", false, func(row dnsCompareRow) []string { return row.IPv6 }},
		{"CNAME", true, func(row dnsCompareRow) []string {
			if row.CNAME == "" {
				return nil
			}
			return []string{row.CNAME}
		}},
	}
	var groups []dnsAnswerGroup
	for _, record := range records {
		group := dnsAnswerGroup{label: record.label, plain: record.optional, same: true}
		answered := false
		for _, row := range rows {
			values := record.read(row)
			answered = answered || len(values) > 0
			group.values = append(group.values, values)
			group.same = group.same && slices.Equal(values, group.values[0])
		}
		if answered || !record.optional {
			groups = append(groups, group)
		}
	}
	return groups
}

// dnsDifferences는 결과 줄에 적을, 서로 다른 레코드와 답하지 못한 서버다.
func dnsDifferences(rows []dnsCompareRow) []string {
	var parts []string
	for _, group := range dnsAnswerGroups(answeredDNSRows(rows)) {
		if !group.same {
			parts = append(parts, group.label)
		}
	}
	for _, row := range rows {
		if row.Status != "ok" {
			parts = append(parts, row.Resolver+" "+row.Status)
		}
	}
	return parts
}

// answeredDNSRows는 비교할 답이 있는 행이다. A에는 답하고 AAAA에는 NXDOMAIN을 준 서버처럼 일부만 답한 행도 넣는다.
func answeredDNSRows(rows []dnsCompareRow) []dnsCompareRow {
	var answered []dnsCompareRow
	for _, row := range rows {
		if row.Status == "ok" || len(row.IPv4) > 0 || len(row.IPv6) > 0 {
			answered = append(answered, row)
		}
	}
	return answered
}

func dnsCompareSummary(host string, rows []dnsCompareRow, matched bool) string {
	differences := strings.Join(dnsDifferences(rows), ", ")
	switch {
	case differences == "":
		return T("observe.dns_compare.same_summary", host, len(rows))
	case matched:
		return host + " · " + differences
	}
	return T("observe.dns_compare.differs_summary", host, differences)
}

func dnsCompareTable(rows []dnsCompareRow) string {
	return strings.Join(dnsAnswerLines(rows, 0, false), "\n")
}

func richDNSAnswers(result Result, key string, width int) []string {
	rows := decodeDNSRows(result.Metrics[key])
	if len(rows) == 0 {
		return nil
	}
	lines := []string{richPanelTop(T("observe.dns_compare.details"), resultLabel(result), "")}
	for _, line := range dnsAnswerLines(rows, max(width-2, 1), true) {
		lines = append(lines, richPanelLine(line, ""))
	}
	return append(lines, richPanelBottom(""))
}

// decodeDNSRows는 --redact나 저장한 report를 거쳐 일반 JSON 값이 된 rows도 읽는다.
func decodeDNSRows(value interface{}) []dnsCompareRow {
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var rows []dnsCompareRow
	if json.Unmarshal(data, &rows) != nil {
		return nil
	}
	return rows
}

// dnsAnswerLines는 레코드 종류마다 답을 모은다. 답이 모두 같으면 한 번만 적는다. width가 0이면 줄을 나누지 않는다.
func dnsAnswerLines(rows []dnsCompareRow, width int, color bool) []string {
	bold, dim, warn := dnsTextStyles(color)
	const labelWidth = len("IPv6 (AAAA)")
	answered := answeredDNSRows(rows)
	resolverWidth := 0
	for _, row := range answered {
		resolverWidth = max(resolverWidth, ansi.StringWidth(row.Resolver))
	}
	pad := func(text string, size int) string {
		return text + strings.Repeat(" ", max(0, size-ansi.StringWidth(text)))
	}
	var lines []string
	add := func(prefix string, prefixWidth int, values []string, style func(string) string) {
		for index, line := range wrapDNSValues(values, width-prefixWidth, width > 0) {
			if index > 0 {
				prefix = strings.Repeat(" ", prefixWidth)
			}
			lines = append(lines, prefix+style(line))
		}
	}
	plain := func(text string) string { return text }
	var groups []dnsAnswerGroup
	if len(answered) > 0 {
		groups = dnsAnswerGroups(answered)
	}
	for _, group := range groups {
		label := bold(pad(group.label, labelWidth)) + "  "
		answer := plain
		if color && !group.plain {
			answer = richDNSAddresses
		}
		if group.same && (len(answered) > 1 || len(rows) == 1) {
			values, style := group.values[0], answer
			if len(values) == 0 {
				values, style = []string{T("observe.dns_compare.none")}, plain
			}
			if len(rows) == 1 {
				add(label, labelWidth+2, values, style)
				continue
			}
			lines = append(lines, label+dim(T("observe.dns_compare.same")))
			add("  ", 2, values, style)
			continue
		}
		if len(answered) > 1 {
			label += warn(T("observe.dns_compare.differs"))
		}
		lines = append(lines, strings.TrimRight(label, " "))
		for index, row := range answered {
			values, style := group.values[index], answer
			if len(values) == 0 {
				values, style = []string{T("observe.dns_compare.none")}, warn
			}
			add("  "+dim(pad(row.Resolver, resolverWidth))+"  ", resolverWidth+4, values, style)
		}
	}
	var ttls []string
	for _, row := range rows {
		if row.TTLSeconds != nil {
			ttls = append(ttls, fmt.Sprintf("%s %ds", row.Resolver, *row.TTLSeconds))
		}
	}
	if len(ttls) > 0 {
		add(bold(pad("TTL", labelWidth))+"  ", labelWidth+2, ttls, dim)
	}
	for _, row := range rows {
		if row.Status == "ok" {
			continue
		}
		line := bold(pad(T("observe.dns_compare.failed"), labelWidth)) + "  " + row.Resolver + " " + warn(row.Status)
		if row.Error != "" && row.Error != row.Status && row.Status != "NXDOMAIN" {
			line += dim(" · " + firstLine(row.Error))
		}
		lines = append(lines, line)
	}
	return lines
}

func dnsTextStyles(color bool) (bold, dim, warn func(string) string) {
	if !color {
		same := func(text string) string { return text }
		return same, same, same
	}
	return richBold, richDim, func(text string) string { return richPaint(text, richYellow, true) }
}

// wrapDNSValues는 값 사이에서만 줄을 나눈다. 주소는 복사해 쓰는 값이라 폭을 넘어도 자르지 않는다.
func wrapDNSValues(values []string, width int, wrap bool) []string {
	if !wrap {
		return []string{strings.Join(values, ", ")}
	}
	var lines []string
	current := ""
	for _, value := range values {
		next := value
		if current != "" {
			next = current + ", " + value
		}
		if current != "" && ansi.StringWidth(next)+1 > width {
			lines = append(lines, current+",")
			next = value
		}
		current = next
	}
	return append(lines, current)
}

// printDNSSubcommandHint는 하위 명령 자리에 host나 모르는 낱말이 왔을 때 그대로 칠 수 있는 명령을 보인다.
func printDNSSubcommandHint(writer io.Writer, word string) {
	doc, _ := findCommandDoc("dns")
	host := "<host>"
	if dnsHostLike(word) {
		host = word
		fmt.Fprintf(writer, "%s\n\n", T("observe.dns_hint.host"))
	} else {
		fmt.Fprintf(writer, "%s\n\n", T("observe.dns_hint.unknown", fmt.Sprintf("%q", word)))
	}
	color := helpColor(writer)
	for _, sub := range doc.subcommands {
		command := strings.ReplaceAll(sub.form, "<host>", host)
		detail := T(doc.subcommandKey(sub.name))
		if color {
			command, detail = richPaint(command, richCyan, true), richDim(detail)
		}
		fmt.Fprintf(writer, "  %s\n      %s\n", command, detail)
	}
}

func dnsHostLike(word string) bool {
	if net.ParseIP(word) != nil {
		return true
	}
	return !strings.HasPrefix(word, "-") && strings.Contains(word, ".") && !strings.ContainsFunc(word, func(char rune) bool {
		return !(char == '.' || char == '-' || char == '_' || char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z')
	})
}
