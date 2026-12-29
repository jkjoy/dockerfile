package main

import (
	"errors"
	"log"
	"slices"
)

type groupPolicy struct {
	settings
	rules        *rules
	globalExempt map[int64]bool
}

func (p *groupPolicy) exempt(id int64) bool {
	return p.globalExempt[id] || slices.Contains(p.White, id)
}
func (p *groupPolicy) blocked(id int64) bool { return slices.Contains(p.Black, id) }

func (b *bot) compile(s settings) (*groupPolicy, error) {
	if s.Action == "" {
		s.Action = "ban"
	}
	if s.Threshold == 0 {
		s.Threshold = requiredYes
	}
	if (s.Action != "ban" && s.Action != "mute" && s.Action != "delete") || s.Threshold < 2 || s.Threshold > 10 {
		return nil, errors.New("invalid moderation settings")
	}
	r, err := newRules(true, s.Keywords, s.Patterns)
	if err != nil {
		return nil, err
	}
	base := b.config.rules
	s.BuiltinOff = s.BuiltinOff || !base.builtin
	s.DryRun = s.DryRun || b.config.dryRun
	r.builtin = !s.BuiltinOff
	r.keywords = append(r.keywords, base.keywords...)
	r.patterns = append(r.patterns, base.patterns...)
	return &groupPolicy{settings: s, rules: r, globalExempt: b.config.exempt}, nil
}

func (b *bot) allowed(group int64) bool {
	return group < 0 && (len(b.config.chats) == 0 || b.config.chats[group])
}

func (b *bot) policy(group int64) (*groupPolicy, bool) {
	if !b.allowed(group) {
		return nil, false
	}
	if p := b.policies[group]; p != nil {
		return p, true
	}
	var s settings
	var err error
	if b.db != nil {
		s, err = b.db.load(group)
		if err != nil {
			log.Printf("chat=%d cannot load settings: %v", group, err)
			return nil, false
		}
	}
	p, err := b.compile(s)
	if err != nil {
		log.Printf("chat=%d invalid settings: %v", group, err)
		return nil, false
	}
	if b.db != nil {
		if b.policies == nil {
			b.policies = make(map[int64]*groupPolicy)
		}
		b.policies[group] = p
	}
	return p, true
}

func (b *bot) saveSettings(group int64, s settings) error {
	if _, err := b.compile(s); err != nil {
		return err
	}
	if err := b.db.save(group, s); err != nil {
		return err
	}
	delete(b.policies, group)
	if s.Disabled || s.DryRun || s.ReportsOff {
		for key, r := range b.reports {
			if r.group == group {
				delete(b.reports, key)
			}
		}
	}
	return nil
}

func (b *bot) record(group int64, e event) {
	if b.db != nil {
		if err := b.db.record(group, e); err != nil {
			log.Printf("chat=%d record: %v", group, err)
		}
	}
}

func (b *bot) track(c chat, status string) {
	if b.db == nil || !c.isGroup() || !b.allowed(c.ID) {
		return
	}
	if status == "left" || status == "kicked" {
		delete(b.known, c.ID)
		delete(b.policies, c.ID)
		for key, r := range b.reports {
			if r.group == c.ID {
				delete(b.reports, key)
			}
		}
		if err := b.db.forget(c.ID); err != nil {
			log.Printf("forget chat: %v", err)
		}
		return
	}
	if b.known == nil {
		b.known = make(map[int64]chat)
	}
	if b.known[c.ID] == c {
		return
	}
	if err := b.db.remember(c.ID, c.Title, c.Type); err != nil {
		log.Printf("remember chat: %v", err)
		return
	}
	b.known[c.ID] = c
}
