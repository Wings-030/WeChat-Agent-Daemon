package pipeline

import (
	"context"
	"sync"
	"time"

	"wechat-agent-daemon/internal/channel"
	"wechat-agent-daemon/internal/runtime"
)

// DebouncedItem captures one message within a coalesced sender window.
type DebouncedItem struct {
	HadQuote    bool
	Kind        channel.MessageKind
	Separate    bool
	ReceiptID   int64
	MessageID   string
	Text        string
	Quote       *channel.QuoteInfo
	Attachments []channel.MediaAttachment
	OccurredAt  time.Time
}

// DebouncedBatch represents sequential messages coalesced from one sender in one chat.
type DebouncedBatch struct {
	AccountID  string
	binding    context.Context
	generation uint64
	Channel    string
	ChatID     string
	SenderID   string
	SenderName string
	IsGroup    bool
	Profile    runtime.Profile
	Items      []DebouncedItem
}

type pendingBatch struct {
	batch DebouncedBatch
	timer *time.Timer
	onDue func(DebouncedBatch)
}

// Debouncer implements lightweight pure time-window coalescing per (channel, chat, sender).
type Debouncer struct {
	queue   *chatQueue
	mu      sync.Mutex
	pending map[string]*pendingBatch
	closed  bool
}

// NewDebouncer constructs a Debouncer.
func NewDebouncer() *Debouncer {
	return &Debouncer{
		queue:   newChatQueue(256),
		pending: make(map[string]*pendingBatch),
	}
}

func debounceKey(ch, chatID, senderID string) string {
	return ch + "\x00" + chatID + "\x00" + senderID
}

// Dispatch schedules an already assembled batch unless shutdown has begun.
func (d *Debouncer) Dispatch(batch DebouncedBatch, onDue func(DebouncedBatch)) {
	ctx := batch.binding
	if ctx == nil {
		ctx = context.Background()
	}
	d.queue.submit(ctx, batch.Channel+"\x00"+batch.ChatID, func() { onDue(batch) })
}

// Add appends item to the sender's pending batch and resets the debounce timer.
// A zero window queues the item immediately in per-chat arrival order.
func (d *Debouncer) Add(meta DebouncedBatch, item DebouncedItem, window time.Duration, onDue func(DebouncedBatch)) {
	if window <= 0 {
		meta.Items = []DebouncedItem{item}
		d.Dispatch(meta, onDue)
		return
	}
	key := debounceKey(meta.Channel, meta.ChatID, meta.SenderID) + "\x00" + meta.AccountID + "\x00" + string(meta.Profile)
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}

	if old := d.pending[key]; old != nil && (old.batch.binding != meta.binding || old.batch.generation != meta.generation) {
		old.timer.Stop()
		delete(d.pending, key)
	}
	if item.Separate {
		if old := d.pending[key]; old != nil {
			old.timer.Stop()
			delete(d.pending, key)
			d.Dispatch(old.batch, old.onDue)
		}
		meta.Items = []DebouncedItem{item}
		d.Dispatch(meta, onDue)
		return
	}
	if pb, ok := d.pending[key]; ok {
		if item.ReceiptID != 0 {
			for _, existing := range pb.batch.Items {
				if existing.ReceiptID == item.ReceiptID {
					return
				}
			}
		}
		pb.batch.Items = append(pb.batch.Items, item)
		if pb.batch.SenderName == "" && meta.SenderName != "" {
			pb.batch.SenderName = meta.SenderName
		}
		pb.timer.Stop()
		next := &pendingBatch{batch: pb.batch, onDue: pb.onDue}
		next.timer = time.AfterFunc(window, func() { d.flushKey(key, next) })
		d.pending[key] = next
		return
	}

	meta.Items = []DebouncedItem{item}
	pb := &pendingBatch{
		batch: meta,
		onDue: onDue,
	}
	pb.timer = time.AfterFunc(window, func() {
		d.flushKey(key, pb)
	})
	d.pending[key] = pb
}

func (d *Debouncer) flushKey(key string, expected *pendingBatch) {
	d.mu.Lock()
	cur, ok := d.pending[key]
	if !ok || cur != expected || d.closed {
		d.mu.Unlock()
		return
	}
	delete(d.pending, key)
	batch := cur.batch
	cb := cur.onDue
	d.mu.Unlock()
	if len(batch.Items) > 0 && cb != nil {
		d.Dispatch(batch, cb)
	}
}

func (d *Debouncer) Reset(ch, chat string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, p := range d.pending {
		if p.batch.Channel == ch && p.batch.ChatID == chat {
			p.timer.Stop()
			delete(d.pending, key)
		}
	}
}

// Recall removes a recalled message from any pending debounce batch for the chat.
func (d *Debouncer) Recall(ch, chatID, messageID string) bool {
	if messageID == "" {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	removed := false
	for key, pb := range d.pending {
		if pb.batch.Channel != ch || pb.batch.ChatID != chatID {
			continue
		}
		kept := pb.batch.Items[:0]
		for _, it := range pb.batch.Items {
			if it.MessageID == messageID {
				removed = true
				continue
			}
			if it.Quote != nil && it.Quote.MessageID == messageID {
				it.Quote = nil
			}
			kept = append(kept, it)
		}
		pb.batch.Items = kept
		if len(kept) == 0 {
			pb.timer.Stop()
			delete(d.pending, key)
		}
	}
	return removed
}

// Close cancels all pending debounce timers cleanly.
func (d *Debouncer) Close() {
	d.mu.Lock()
	d.closed = true
	for k, pb := range d.pending {
		pb.timer.Stop()
		delete(d.pending, k)
	}
	d.mu.Unlock()
	d.queue.close()
}
