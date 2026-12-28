package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// Mascota que acompaña junto al cuadro de texto. Todo ocurre en el equipo: ni
// sus frases ni su nacimiento usan la API, y el agente no sabe que existe.

const (
	buddyArtWidth = 12
	buddyWidth    = 16 // columna que ocupa junto al cuadro
	buddyMinWidth = 86 // con menos ancho solo se muestra la cara
	buddyNameSize = 14
	buddyHatching = 6 // pasos hasta que se abre el huevo
	buddyPace     = 600 * time.Millisecond
	buddyTalk     = 8 * time.Second
	buddyQuiet    = 25 * time.Second // silencio mínimo entre comentarios
	buddySleep    = 5 * time.Minute
)

// Cada @ es un ojo.
type buddySpecies struct {
	name, face string
	art        [4]string
}

var buddyKinds = []buddySpecies{
	{"octopus", "~(@ @)~", [4]string{
		`   .---.`,
		`  ( @ @ )`,
		`  (  ~  )`,
		`  /\/|\/\`}},
	{"crab", "V(@ @)V", [4]string{
		` V  ___  V`,
		`  \(@ @)/`,
		`   (_=_)`,
		`   / | \`}},
	{"turtle", "(@)_/#\\_", [4]string{
		`     ____`,
		`  _ / /\ \`,
		` (@)|_\/_|>`,
		`    "    "`}},
	{"pufferfish", "<@ o @>", [4]string{
		`  .'^^^'.`,
		` < @   @ >`,
		` <   o   >`,
		`  '.vvv.'`}},
	{"jellyfish", "(@ w @)", [4]string{
		`   .---.`,
		`  / @ @ \`,
		`  \__w__/`,
		`   ) ( (`}},
	{"penguin", "(@ v @)", [4]string{
		`    .-.`,
		`   (@ @)`,
		`  /( v )\`,
		`    " "`}},
	{"axolotl", "}(@ _ @){", [4]string{
		` \\ ___ //`,
		` -(@ _ @)-`,
		` //(   )\\`,
		`    " "`}},
	{"shark", "<@ vv ><", [4]string{
		`     /|`,
		` ___/ |__`,
		`<  @     ><`,
		` \vvv__/`}},
}

var buddyEggs = [2][4]string{
	{`    ___`, `   / . \`, `  | '  .|`, `   \___/`},
	{`    ___`, `   /\/\/\`, `  | '  .|`, `   \___/`},
}

type buddyRarity struct {
	name   string
	weight int // de cada 100
	floor  int // mínimo de sus cualidades
	light  string
	dark   string
}

var buddyRarities = []buddyRarity{
	{"common", 60, 5, "#2F55C8", "#6C93FF"},
	{"uncommon", 25, 15, "#1E7F4F", "#5FD79B"},
	{"rare", 10, 25, "#0E7C99", "#5FD7FF"},
	{"epic", 4, 35, "#7A35B8", "#C792EA"},
	{"legendary", 1, 50, "#9A6700", "#FFC857"},
}

var buddyStats = [5]string{"Focus", "Courage", "Mischief", "Wisdom", "Appetite"}

var buddyNames = []string{
	"Coral", "Bubbles", "Marlow", "Kelpie", "Pebble", "Nami", "Drift", "Sushi", "Tango", "Pearl", "Barnaby", "Finn",
	"Mochi", "Splash", "Ripple", "Captain", "Noodle", "Salty", "Brine", "Olive", "Squirt", "Tide", "Anchor", "Moby",
}

var buddyEyes = []string{"°", "•", "o", "*", "^"}

type buddyData struct {
	Name    string    `json:"name"`
	Species string    `json:"species"`
	Rarity  string    `json:"rarity"`
	Eyes    string    `json:"eyes"`
	Stats   [5]int    `json:"stats"`
	Hatched time.Time `json:"hatched"`
	Pets    int       `json:"pets"`
	Hidden  bool      `json:"hidden,omitempty"`
}

func newBuddy(now time.Time) buddyData {
	b := buddyData{
		Name: buddyNames[rand.IntN(len(buddyNames))], Species: buddyKinds[rand.IntN(len(buddyKinds))].name,
		Eyes: buddyEyes[rand.IntN(len(buddyEyes))], Hatched: now,
	}
	luck := rand.IntN(100)
	var rarity buddyRarity
	for _, rarity = range buddyRarities {
		if luck -= rarity.weight; luck < 0 {
			break
		}
	}
	b.Rarity = rarity.name
	// Una cualidad destaca y otra queda baja, para que tenga carácter.
	best, worst := rand.IntN(5), rand.IntN(4)
	if worst >= best {
		worst++
	}
	for i := range b.Stats {
		b.Stats[i] = min(100, rarity.floor+rand.IntN(40))
	}
	b.Stats[best] = min(100, rarity.floor+55+rand.IntN(30))
	b.Stats[worst] = max(1, rarity.floor-5+rand.IntN(10))
	return b
}

func (b buddyData) kind() buddySpecies {
	return buddyKinds[max(0, slices.IndexFunc(buddyKinds, func(k buddySpecies) bool { return k.name == b.Species }))]
}

func (b buddyData) rarity() (int, buddyRarity) {
	i := max(0, slices.IndexFunc(buddyRarities, func(r buddyRarity) bool { return r.name == b.Rarity }))
	return i, buddyRarities[i]
}

func (b buddyData) style() lipgloss.Style {
	_, rarity := b.rarity()
	return lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: rarity.light, Dark: rarity.dark})
}

// character es su cualidad más alta.
func (b buddyData) character() int {
	best := 0
	for i, value := range b.Stats {
		if value > b.Stats[best] {
			best = i
		}
	}
	return best
}

func (b buddyData) validate() error {
	if !slices.ContainsFunc(buddyKinds, func(k buddySpecies) bool { return k.name == b.Species }) {
		return fmt.Errorf("unknown species %q", b.Species)
	}
	if !slices.Contains(buddyEyes, b.Eyes) {
		return errors.New("invalid eyes")
	}
	_, err := buddyName(b.Name)
	return err
}

func buddyName(text string) (string, error) {
	name := strings.Join(strings.Fields(terminalText(text)), " ")
	if name == "" || ansi.StringWidth(name) > buddyNameSize {
		return "", fmt.Errorf("use a name of 1 to %d characters", buddyNameSize)
	}
	return name, nil
}

func buddyPath() (string, error) {
	path, err := settingsPath()
	return filepath.Join(filepath.Dir(path), "buddy.json"), err
}

// loadBuddy devuelve nil si todavía no hay mascota.
func loadBuddy() (*buddyData, error) {
	path, err := buddyPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var b buddyData
	if err == nil {
		err = json.Unmarshal(data, &b)
	}
	if err == nil {
		err = b.validate()
	}
	if err != nil {
		return nil, fmt.Errorf("check %s: %w", path, err)
	}
	return &b, nil
}

func (b buddyData) save() error {
	path, err := buddyPath()
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Dir(path), path, append(data, '\n'))
}

// buddyLines son las frases según lo que ocurre.
var buddyLines = map[string][]string{
	"hello":  {"Hi! I live here now.", "Ahoy!", "Reporting for duty."},
	"back":   {"I'm back! Did you miss me?", "That was a nice nap."},
	"called": {"You called?", "That's me!", "I'm right here."},
	"pet":    {"♥ ♥ ♥", "♥ Again! Again!", "♥ Best human ever.", "♥ A little to the left…"},
	"done":   {"Nice work, team.", "Smooth sailing.", "Another one done.", "High fin!", "That went swimmingly."},
	"failed": {"Oof. Rough waters.", "I saw nothing.", "Read the last line first.", "It happens to every fish."},
	"error":  {"Did we lose the signal?", "Deep breath. Try /continue."},
	"stop":   {"All stop!", "Dropping the anchor.", "OK, I'll wait."},
}

// buddyTraits añade frases de "done" según su carácter.
var buddyTraits = [5][]string{
	{"Did you run the tests?", "One thing at a time.", "Small commits, calm seas."},
	{"What's next? Something bigger!", "Refactor it. I dare you.", "No bug scares me."},
	{"I may have moved a semicolon.", "Delete node_modules. For fun.", "It wasn't me."},
	{"Names matter. So do snacks.", "The simplest version usually wins.", "Future you will read this."},
	{"Is it lunch yet?", "I'd trade that for a shrimp.", "Coffee break?"},
}

// buddy es el estado en pantalla de la mascota.
type buddy struct {
	buddyData
	hatching int // pasos que faltan para que nazca
	ticks    int
	saying   string
	until    time.Time
	spoke    time.Time
	ticking  bool
}

type buddyTickMsg struct{}

func (u *ui) buddyVisible() bool { return u.pet != nil && !u.pet.Hidden }

// promptWidth es el ancho del cuadro de texto, sin la mascota.
func (u *ui) promptWidth() int {
	if u.buddyVisible() && u.width >= buddyMinWidth {
		return u.width - buddyWidth
	}
	return u.width
}

func (u *ui) fitPrompt() {
	u.input.SetWidth(u.promptWidth() - 1)
	u.fitInput()
}

// buddyTick mantiene un solo reloj, y ninguno si la mascota está oculta.
func (u *ui) buddyTick() tea.Cmd {
	if !u.buddyVisible() || u.pet.ticking {
		return nil
	}
	u.pet.ticking = true
	return tea.Tick(buddyPace, func(time.Time) tea.Msg { return buddyTickMsg{} })
}

func (u *ui) buddyStep() tea.Cmd {
	if u.pet == nil {
		return nil
	}
	p := u.pet
	p.ticking = false
	p.ticks++
	if p.hatching > 0 {
		if p.hatching--; p.hatching == 0 {
			u.showBuddy()
			p.say("hello")
		}
	}
	if p.saying != "" && time.Now().After(p.until) {
		p.saying = ""
	}
	return u.buddyTick()
}

func (b *buddy) say(event string) {
	lines := buddyLines[event]
	if event == "done" {
		lines = slices.Concat(lines, buddyTraits[b.character()])
	}
	b.saying = lines[rand.IntN(len(lines))]
	b.spoke = time.Now()
	b.until = b.spoke.Add(buddyTalk)
}

// react comenta algo de vez en cuando, sin interrumpir.
func (u *ui) react(event string) {
	if u.buddyVisible() && u.pet.hatching == 0 && time.Since(u.pet.spoke) > buddyQuiet && rand.IntN(2) == 0 {
		u.pet.say(event)
	}
}

func (u *ui) saveBuddy() {
	if err := u.pet.save(); err != nil {
		u.failure(fmt.Errorf("could not save your buddy: %w", err))
	}
}

func (u *ui) buddyCommand(argument string) tea.Cmd {
	if u.pet == nil {
		// Puede haber nacido en otra ventana. Un archivo dañado no se pisa.
		saved, err := loadBuddy()
		if err != nil {
			u.failure(err)
			return nil
		}
		if saved != nil {
			u.pet = &buddy{buddyData: *saved}
			u.fitPrompt()
		}
	}
	action, rest, _ := strings.Cut(argument, " ")
	if u.pet == nil {
		if argument != "" {
			u.hint = "You have no buddy yet. Type /buddy to hatch one"
			return nil
		}
		u.pet = &buddy{buddyData: newBuddy(time.Now()), hatching: buddyHatching}
		u.saveBuddy()
		u.fitPrompt()
		u.notice("An egg is hatching…")
		return u.buddyTick()
	}
	p := u.pet
	if p.hatching > 0 {
		u.hint = "Wait for the egg to hatch"
		return nil
	}
	show := func() {
		if p.Hidden {
			p.Hidden = false
			p.say("back")
			u.saveBuddy()
			u.fitPrompt()
		}
	}
	switch action {
	case "":
		show()
		u.showBuddy()
	case "pet":
		show()
		p.Pets++
		p.say("pet")
		u.saveBuddy()
	case "on":
		show()
	case "off":
		if !p.Hidden {
			p.Hidden, p.saying = true, ""
			u.saveBuddy()
			u.fitPrompt()
		}
		u.hint = p.Name + " is resting. Use /buddy on to bring it back"
	case "name":
		name, err := buddyName(rest)
		if err != nil {
			u.hint = err.Error()
			return nil
		}
		p.Name = name
		u.saveBuddy()
		u.hint = "Its name is now " + name
	default:
		u.hint = "Use /buddy, /buddy pet, /buddy name <name>, /buddy off or /buddy on"
	}
	return u.buddyTick()
}

// showBuddy añade su ficha a la conversación.
func (u *ui) showBuddy() {
	b := u.pet.buddyData
	u.screen.follow = true
	u.print(func() string {
		stars, rarity := b.rarity()
		lines := []string{
			styleBold.Render(b.Name) + styleDim.Render(" the "+b.Species),
			b.style().Render(strings.Repeat("★", stars+1)+strings.Repeat("☆", len(buddyRarities)-stars-1)) + styleDim.Render(" "+rarity.name),
			"",
		}
		for _, line := range b.kind().art {
			lines = append(lines, b.style().Render(strings.ReplaceAll(line, "@", b.Eyes)))
		}
		lines = append(lines, "")
		for i, name := range buddyStats {
			value := max(0, min(100, b.Stats[i]))
			lines = append(lines, fmt.Sprintf("%-9s", name)+b.style().Render(strings.Repeat("━", value/10))+
				styleDim.Render(strings.Repeat("─", 10-value/10)+fmt.Sprintf(" %3d", value)))
		}
		lines = append(lines, "", styleDim.Render("Hatched "+b.Hatched.Format(time.DateOnly)+" · petted "+countOf(b.Pets, "time")))
		card := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(b.style().GetForeground()).
			Padding(0, 2).MarginLeft(2).Render(strings.Join(lines, "\n"))
		return "\n" + card + "\n" + hang("  ", styleDim.Render("/buddy pet · /buddy name <name> · /buddy off"), u.width)
	})
}

func (u *ui) buddyEyes() string {
	p := u.pet
	switch {
	case strings.HasPrefix(p.saying, "♥"):
		return "^"
	case p.ticks%8 == 7, !u.working && time.Since(u.lastKey) > buddySleep:
		return "-"
	}
	return p.Eyes
}

// buddySprite devuelve las cuatro filas del dibujo y la del nombre.
func (u *ui) buddySprite() []string {
	p := u.pet
	art, name := p.kind().art, p.Name
	if p.hatching > 0 {
		art, name = buddyEggs[0], "…"
		if p.hatching <= buddyHatching/2 {
			art = buddyEggs[1]
		}
	}
	margin := strings.Repeat(" ", 2+p.ticks/4%2)
	eyes := u.buddyEyes()
	var rows []string
	for _, line := range art {
		rows = append(rows, margin+p.style().Render(strings.ReplaceAll(line, "@", eyes)))
	}
	gap := max(0, (buddyArtWidth-ansi.StringWidth(name))/2)
	return append(rows, strings.Repeat(" ", 1+gap)+styleDim.Render(name))
}

// buddySpeech es la fila vacía sobre el cuadro, con lo que dice. En terminales
// estrechas incluye también la cara.
func (u *ui) buddySpeech() string {
	p, width := u.pet, u.promptWidth()-1
	face := ""
	if width == u.width-1 {
		face = p.style().Render(strings.ReplaceAll(p.kind().face, "@", u.buddyEyes()))
		if p.hatching > 0 {
			face = p.style().Render("( . ' )")
		}
	}
	text := ""
	if p.saying != "" {
		text = styleDim.Italic(true).Render(ansi.Truncate("“"+p.saying+"”", max(1, width-ansi.StringWidth(face)-2), "…")) + " "
	}
	text += face
	return strings.Repeat(" ", max(0, width-ansi.StringWidth(text))) + text
}

// withBuddy coloca la mascota a la derecha del cuadro, alineada por abajo, sin
// ocupar más filas.
func (u *ui) withBuddy(lines []string, footer bool) []string {
	if !u.buddyVisible() {
		return lines
	}
	lines[0] = u.buddySpeech()
	width := u.promptWidth()
	if width == u.width {
		return lines
	}
	sprite := u.buddySprite()
	if !footer {
		sprite = sprite[:4] // el menú ocupa la fila del nombre
	}
	rows := strings.Split(strings.Join(lines, "\n"), "\n")
	first := len(rows) - len(sprite)
	for i, line := range sprite {
		if row := first + i; row >= 0 {
			rows[row] += strings.Repeat(" ", max(0, width-ansi.StringWidth(rows[row]))) + line
		}
	}
	return rows
}
