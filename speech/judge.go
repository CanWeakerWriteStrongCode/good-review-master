package speech

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"good-review-master/config"
	"good-review-master/onebot"
)

// 判定：这条消息是不是冲着机器人来的。纯函数，不读 Router 状态，便于穷举单测。
// 这里不判断"要不要回"（那是主动接话的裁判，见 proactive.go），
// 只判断"有没有明确对象"，是分发前的第一道门。

// IsAddressed 判断一条消息是不是冲机器人来的：私聊、标准 mention 段、
// 实现端 @ 标记，或手打的「@昵称」都算。
//
// allowNickname 控制昵称前缀是否作数：多账号且昵称重名时，@昵称 分不清是哪个号，
// 调用方要传 false（工作空间里只有一个号、或昵称唯一时才传 true）。
//
// 只 @ 了别人（mention 段里没有本账号）时返回 false——这种消息不该回复。
func IsAddressed(event onebot.Event, content string, cfg *config.Config, allowNickname bool) bool {
	// 机器人发言不作触发源：同平台其他账号的 self openid 发来的消息直接跳过
	// （消息仍照常入库、进聊天记录，只是不触发回复或主动插话）。
	if cfg != nil && isPeerRobot(cfg, event.UserID) {
		return false
	}
	if event.IsPrivate() || event.MentionsBot() || event.AdapterAtMe() {
		return true
	}
	// 「@你」不作数：实现端不会把 @ 替换成这个字面量，它出现在正文里
	// 只可能是聊天内容本身。
	if !allowNickname || cfg == nil || cfg.BotNickname == "" {
		return false
	}
	_, ok := nicknamePrefixAt(content, cfg.BotNickname)
	return ok
}

// isPeerRobot 判断 sender 是否是同平台其他机器人账号。
func isPeerRobot(cfg *config.Config, userID string) bool {
	if cfg == nil || userID == "" {
		return false
	}
	for _, peer := range cfg.PeerRobots {
		if peer != "" && peer == userID {
			return true
		}
	}
	return false
}

// nicknamePrefixAt 判断 content 是否以「@昵称」开头，且昵称之后是边界
// （空白、括号、标点或结尾）。返回前缀字节长度。
//
// 边界要求是为了避免「@好评大师2」命中「好评大师」：昵称后紧跟字母/数字/汉字
// 说明那只是另一个名字的前缀，不算点了这个机器人。
func nicknamePrefixAt(content, nickname string) (int, bool) {
	if nickname == "" || !strings.HasPrefix(content, "@"+nickname) {
		return 0, false
	}
	prefixLen := len("@") + len(nickname)
	rest := content[prefixLen:]
	if rest == "" {
		return prefixLen, true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	if unicode.IsSpace(r) || unicode.IsPunct(r) {
		return prefixLen, true
	}
	return 0, false
}

// stripCQPrefix 去除消息开头的 @ 标记，让后面的文本能命中关键字。
// 支持「@昵称(ID)」与手打的「@昵称」两种写法。
// 只用于路由匹配；聊天记录里的完整内容不会被改动。
func stripCQPrefix(rawMsg string, cfg *config.Config) string {
	text := strings.TrimSpace(rawMsg)
	// 每轮只剥一个标记，剥完再看下一个；一条消息可能先后 @ 了多个人，机器人不一定排第一
	for {
		before := text
		if trimmed := trimLeadingMentionToken(text); trimmed != text {
			text = trimmed
		} else if cfg.BotNickname != "" {
			if prefixLen, ok := nicknamePrefixAt(text, cfg.BotNickname); ok {
				text = text[prefixLen:]
			}
		}
		text = strings.TrimSpace(text)
		if text == before {
			break
		}
	}
	return text
}

// trimLeadingMentionToken 去掉开头的「@昵称(ID)」；没有 ID 括号时原样返回。
func trimLeadingMentionToken(text string) string {
	if !strings.HasPrefix(text, "@") {
		return text
	}
	open := strings.IndexByte(text, '(')
	if open < 0 {
		return text
	}
	closeIdx := strings.IndexByte(text[open+1:], ')')
	if closeIdx < 0 {
		return text
	}
	return text[open+1+closeIdx+1:]
}
