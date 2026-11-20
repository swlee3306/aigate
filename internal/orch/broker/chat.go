package broker

import "time"

// docs/62: the dashboard chatbot's two read-class broker ops. chat_turn is one
// model hop (the broker's own limit is 90 s); chat_status reads the master
// switch and the unspent budget percentage. The calls are made by
// api/chat.go through Client.Do, which keeps the strict reply handling.
const (
	OpChatTurn   = "chat_turn"
	OpChatStatus = "chat_status"
	// OpSetChatSwitch turns the chat master switch on or off at runtime (unsigned,
	// session click; called only from api/chat_switch.go, never by the chat package).
	OpSetChatSwitch = "set_chat_switch"
)

func init() {
	defaultTimeouts[OpChatTurn] = 93 * time.Second
	defaultTimeouts[OpChatStatus] = 8 * time.Second
	defaultTimeouts[OpSetChatSwitch] = 15 * time.Second
}
