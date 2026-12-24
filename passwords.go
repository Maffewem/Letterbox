package main

// Passwords that guessers try first. Guesses are limited to about a hundred a day per account, so what matters is
// refusing anything near the top of their lists: a common word, a name or a keyboard run, dressed up with
// digits, symbols or look-alike letters. Nothing is sent anywhere to check this.

import (
	"strings"
	"unicode"
)

var weakWords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`
password passwords passwort passcode pass word pwd parola secret secrets private security secure login logon signin signon access
admin administrator root user username guest test testing tester demo default changeme change temp temporary welcome
hello hi hey letmein let me in openup open sesame opensesame whatever nothing something anything trustno trust noone
iloveyou ilove loveyou love you lovely lover loveme fuckyou fuckoff fuck bollocks bugger shit bitch asshole pussy sexy sex hottie
monkey dragon master shadow sunshine princess prince king queen angel angels superman batman spiderman ironman wonderwoman superstar
star starwars startrek pokemon pikachu minecraft fortnite roblox nintendo playstation xbox gaming gamer hunter killer ninja
football footballer baseball basketball hockey cricket rugby tennis golf golfer soccer fishing cycling
arsenal chelsea liverpool everton tottenham spurs manchester manutd mancity united city rangers celtic leeds newcastle
westham villa astonvilla wolves england scotland wales ireland britain british london
charlie buster bailey molly bella daisy poppy max milo teddy alfie oscar rosie lucky tigger jasper coco luna ruby
michael michelle jennifer jessica jordan daniel thomas andrew joshua matthew matt robert james john david george william harry harrypotter
jack oliver amelia emma emily olivia sophie chloe hannah charlotte ashley nicole amanda samantha elizabeth sarah laura rebecca
anthony steven stephen paul mark peter richard christopher chris alexander alex benjamin joseph edward simon martin kevin
mum mummy mom mommy dad daddy nan nana grandad family baby babygirl babyboy mybaby kids children wife husband
summer winter spring autumn christmas xmas holiday birthday easter halloween
january february march april may june july august september october november december
monday tuesday wednesday thursday friday saturday sunday
red orange yellow green blue purple pink black white silver gold golden rainbow
computer internet google facebook instagram youtube twitter tiktok whatsapp apple iphone samsung android microsoft windows linux amazon netflix spotify
mustang ferrari porsche lamborghini corvette mercedes harley yamaha honda toyota ford bmw audi jaguar
cheese chocolate banana cookie cookies coffee pepper ginger flower flowers butterfly dolphin tiger lion eagle panda kitten kitty puppy dog doggy cat cats horse
house home family money bank banking letterbox documents document paperless letters letter post postbox mail
qaz wsx edc rfv tgb yhn qazwsx zaq xsw zxc zaqxsw qweasd asdqwe qweasdzxc abc abcabc xyz blink asd
freedom peace jesus christ god blessed heaven faith hope grace music guitar metallica nirvana beatles
the my is and for one two three ok yes no new old best big super cool great good happy smile lol haha
`) {
		m[w] = true
	}
	return m
}()

var lookAlikes = strings.NewReplacer("0", "o", "1", "i", "3", "e", "4", "a", "5", "s", "7", "t", "8", "b", "@", "a", "$", "s", "!", "i", "|", "l", "+", "t")

func lettersOnly(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) {
			return r
		}
		return -1
	}, s)
}

// keyRun is three or more neighbouring keys or letters in a row, either way round, or one letter repeated.
func keyRun(s string) bool {
	if len(s) < 3 {
		return false
	}
	if strings.Count(s, s[:1]) == len(s) {
		return true
	}
	for _, row := range []string{"qwertyuiop", "asdfghjkl", "zxcvbnm", "abcdefghijklmnopqrstuvwxyz", "poiuytrewq", "lkjhgfdsa", "mnbvcxz", "zyxwvutsrqponmlkjihgfedcba"} {
		if strings.Contains(row, s) {
			return true
		}
	}
	return false
}

// madeOf reports whether s is nothing but up to most well-known words, names or key runs.
func madeOf(s string, most int, own map[string]bool) bool {
	fewest := make([]int, len(s)+1)
	for i := 1; i <= len(s); i++ {
		fewest[i] = most + 1
		for j := range i {
			if w := s[j:i]; fewest[j] < fewest[i]-1 && (weakWords[w] || own[w] || keyRun(w)) {
				fewest[i] = fewest[j] + 1
			}
		}
	}
	return fewest[len(s)] <= most
}

// commonPassword says whether a guesser would get to this password early. own is anything known about the
// person: their username and name.
func commonPassword(pw string, own ...string) bool {
	low := strings.ToLower(pw)
	kinds := map[rune]bool{}
	for _, r := range low {
		kinds[r] = true
	}
	if len(kinds) < 5 { // aaaaaaaaaa, abababab12
		return true
	}
	mine := map[string]bool{}
	for _, o := range own {
		for _, w := range strings.FieldsFunc(strings.ToLower(o), func(r rune) bool { return !unicode.IsLetter(r) }) {
			if len(w) >= 3 {
				mine[w] = true
			}
		}
	}
	ends := func(r rune) bool { return !unicode.IsLetter(r) }
	for _, s := range []string{lettersOnly(low), lettersOnly(lookAlikes.Replace(strings.TrimFunc(low, ends))), lettersOnly(lookAlikes.Replace(low))} {
		if madeOf(s, 2, mine) { // also true when there are no letters at all: a date or phone number
			return true
		}
	}
	return false
}
