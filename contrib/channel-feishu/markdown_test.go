package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestEscapePostMarkdown(t *testing.T) {
	for _, tc := range []struct {
		name, in, want string
	}{
		{"item", "- Item (4 x $25): about **$100**", `- Item (4 x \$25): about **\$100**`},
		{"total", "- **USD total**: **$1,234.56** (base $1,000.00 + shipping $234.56)",
			`- **USD total**: **\$1,234.56** (base \$1,000.00 + shipping \$234.56)`},
		{"fuel", "- **Fuel**: $300 / 10 = **$30.0 / day**", `- **Fuel**: \$300 / 10 = **\$30.0 / day**`},
		{"four prices", "US$100 -$50 +$10 (**$60**)", `US\$100 -\$50 +\$10 (**\$60**)`},
		{"digits", "$0 $12.5k ($50) $ 5 $.50 $９ $", `\$0 \$12.5k (\$50) $ 5 $.50 $９ $`},
		{"math", `$$100 + 200$$ $$...$$ $x + y$ $a_i$ $\alpha + 1$ $O(n)$ $5`,
			`$$100 + 200$$ $$...$$ $x + y$ $a_i$ $\alpha + 1$ $O(n)$ \$5`},
		{"backslashes", `\$100 \\$100 \\\$100 \\\\$100`, `\$100 \\\$100 \\\$100 \\\\\$100`},
		{"multibyte", `共$100元，已付\$50元，余\\$50元`, `共\$100元，已付\$50元，余\\\$50元`},
		{"mention", `<at user_id="ou_123">User $1</at> $2`, `<at user_id="ou_123">User $1</at> \$2`},
		{"bare URLs", "https://example.com/item?p=$100 http://example.com/$1 $2",
			`https://example.com/item?p=$100 http://example.com/$1 \$2`},
		{"uppercase URL", "HTTPS://example.com/$1 $2", `HTTPS://example.com/$1 \$2`},
		{"URL punctuation", "链接：https://example.com/item，共**$100**（原价**$120**）",
			`链接：https://example.com/item，共**\$100**（原价**\$120**）`},
		{"IRI path", "https://example.com/商品１/$1。$2", `https://example.com/商品１/$1。\$2`},
		{"wrapped URL", "(https://example.com/a(b)/$1)$2", `(https://example.com/a(b)/$1)\$2`},
		{"URL label", "[https://example.com/$1](p/$2)$3", `[https://example.com/$1](p/$2)\$3`},
		{"link", "[pay **$100**](https://example.com/p/$100)", `[pay **\$100**](https://example.com/p/$100)`},
		{"image", "![for $3](<img ) $1.png>)$4", `![for \$3](<img ) $1.png>)\$4`},
		{"parentheses", "[pay](https://example.com/a(b(c)/$1)/$2)$3", `[pay](https://example.com/a(b(c)/$1)/$2)\$3`},
		{"escaped parentheses", `[pay](p/\)/$1) $2`, `[pay](p/\)/$1) \$2`},
		{"escaped bracket", `foo\]($100)`, `foo\](\$100)`},
		{"missing opener", `foo]($100) \[foo]($100)`, `foo](\$100) \[foo](\$100)`},
		{"escaped bracket in label", `[foo\]($100)](p/$1)`, `[foo\](\$100)](p/$1)`},
		{"nested label", `[a [b] c\\](p/$1)$2`, `[a [b] c\\](p/$1)\$2`},
		{"prices after label", "[Item A]($25 x 4 = **$100**)", `[Item A](\$25 x 4 = **\$100**)`},
		{"multiline prose", "[Note](see below\n- Item: $25, total **$100**)",
			"[Note](see below\n- Item: \\$25, total **\\$100**)"},
		{"less than in query", `[link](https://example.com/?a<1) $50 and **$100** <at user_id="ou_1">u</at> 1)`,
			`[link](https://example.com/?a<1) \$50 and **\$100** <at user_id="ou_1">u</at> 1)`},
		{"angle and title", `[x](  <a \<$1\>> "a \"$2" )$3`, `[x](  <a \<$1\>> "a \"$2" )\$3`},
		{"single quoted title", "[x](\tp/$1\t'$2')$3", "[x](\tp/$1\t'$2')\\$3"},
		{"parenthesized title", `[x](p/$1 (a \($2\)))$3`, `[x](p/$1 (a \($2\)))\$3`},
		{"nested angle", "[x](<a<$1>)", `[x](<a<\$1>)`},
		{"angle suffix", "[x](<$1>oops)", `[x](<\$1>oops)`},
		{"title without space", `[x](<$1>"$2")`, `[x](<\$1>"\$2")`},
		{"title suffix", `[x](p/$1 "$2" extra)`, `[x](p/\$1 "\$2" extra)`},
		{"nested title", "[x](p ($1 ($2)))", `[x](p (\$1 (\$2)))`},
		{"multiline title", "[x](p 'a\n$1')", "[x](p 'a\n\\$1')"},
		{"multiline angle", "[x](<a\\\n$1>)", "[x](<a\\\n\\$1>)"},
		{"multiline path", "[x](p/\r\n$1)", "[x](p/\r\n\\$1)"},
		{"control in path", "[x](p/\\\x01$1)", "[x](p/\\\x01\\$1)"},
		{"nonbreaking space in path", "[x](p/\u00a0$1)", "[x](p/\u00a0\\$1)"},
		{"space in parens", "[x](p/($1 x))", `[x](p/(\$1 x))`},
		{"incomplete destination", "[pay](p/$1 and $2", `[pay](p/\$1 and \$2`},
		{"inline", "`$100` ``$100`` $2", "`$100` ``$100`` \\$2"},
		{"exact runs", "``a `$1` ```$2``` b`` $3", "``a `$1` ```$2``` b`` \\$3"},
		{"unclosed", "`$100", "`\\$100"},
		{"unmatched run", "``$1 `$2` $3", "``\\$1 `$2` \\$3"},
		{"escaped opener", "\\`$1` $2", "\\`\\$1` \\$2"},
		{"multiline", "`a\n$1` $2", "`a\n$1` \\$2"},
		{"paragraphs", "`$1\n\n$2`", "`\\$1\n\n\\$2`"},
		{"inline fake fence", "``` $1 ``` $2\n$3", "``` $1 ``` \\$2\n\\$3"},
		{"invalid fence info", "```go` $1\n$2", "```go` \\$1\n\\$2"},
		{"four spaces", "    ~~~\n$1", "    ~~~\n\\$1"},
		{"tab before closer", "```\n\t``` \n$1\n   ```\t\n$2", "```\n\t``` \n$1\n   ```\t\n\\$2"},
		{"unclosed fence", "$1\n~~~sh\n$2", "\\$1\n~~~sh\n$2"},
		{"backtick fence", "$1\n   ````sh\n$2\n```\n$3\n~~~~\n$4\n  `````\n$5",
			"\\$1\n   ````sh\n$2\n```\n$3\n~~~~\n$4\n  `````\n\\$5"},
		{"tilde fence", "~~~\r\n$1\r\n    ~~~\r\n$2\r\n~~~ text\r\n$3\r\n   ~~~\r\n$4",
			"~~~\r\n$1\r\n    ~~~\r\n$2\r\n~~~ text\r\n$3\r\n   ~~~\r\n\\$4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := escapePostMarkdown(tc.in); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if got := escapePostMarkdown(tc.want); got != tc.want {
				t.Fatalf("second pass changed %q to %q", tc.want, got)
			}
		})
	}
}

func TestLinkDestinationDepth(t *testing.T) {
	for _, depth := range []int{32, 33} {
		s := "(" + strings.Repeat("(", depth) + "$1" + strings.Repeat(")", depth) + ")"
		want := len(s)
		if depth > 32 {
			want = 0
		}
		if got := linkDestinationLen(s); got != want {
			t.Errorf("depth %d: got %d, want %d", depth, got, want)
		}
	}
}

func TestEscapePostMarkdownUnclosedLinks(t *testing.T) {
	for _, prefix := range []string{strings.Repeat("](", 4000), strings.Repeat("](<", 2666)} {
		if got := escapePostMarkdown(prefix + "$1"); got != prefix+`\$1` {
			t.Errorf("unclosed links starting with %q swallowed the price", prefix[:3])
		}
	}
}

func BenchmarkEscapePostMarkdownUnclosedLinks(b *testing.B) {
	for _, pattern := range []string{"](", "](<", "[](", "[](<"} {
		for _, size := range []int{2000, 4000, 8000} {
			b.Run(fmt.Sprintf("%s/%d", pattern, size), func(b *testing.B) {
				s := strings.Repeat(pattern, size/len(pattern)) + "$1"
				for b.Loop() {
					escapePostMarkdown(s)
				}
			})
		}
	}
}
