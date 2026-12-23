package core

// splitdefaults.go — базовый список чёрного режима для свежей установки
// десктопа (Windows / macOS / Linux; источник: split-defaults-v1.txt,
// решение владельца 23.12.2026).
//
// Содержит домены ([domains]) и подсети Telegram ([cidr]), потому что
// настольный клиент Telegram ходит на дата-центры по IP без DNS.
// Применяется ТОЛЬКО когда у пользователя ещё нет сохранённого
// tunnel-domains.txt; существующие списки пользователей не трогаем.

// DefaultBlackRoutes — канонический текст списка чёрного режима (по одной
// записи на строку, без комментариев, чтобы сразу показывать в текстовом
// поле настроек и разбирать через ParseDirectDomains).
const DefaultBlackRoutes = `telegram.org
t.me
telegram.me
telesco.pe
telegra.ph
tdesktop.com
cdn-telegram.org
whatsapp.com
whatsapp.net
wa.me
web.whatsapp.com
youtube.com
youtu.be
ytimg.com
googlevideo.com
ggpht.com
youtubei.googleapis.com
youtube-nocookie.com
instagram.com
cdninstagram.com
facebook.com
facebook.net
fbcdn.net
fbsbx.com
threads.net
openai.com
chatgpt.com
chat.com
oaistatic.com
oaiusercontent.com
auth.openai.com
auth0.openai.com
api.openai.com
statsig.com
statsigapi.net
featuregates.org
intercom.io
anthropic.com
claude.ai
claude.com
claudeusercontent.com
gemini.google.com
aistudio.google.com
generativelanguage.googleapis.com
deepmind.google
deepmind.com
accounts.google.com
oauth2.googleapis.com
cloudcode-pa.googleapis.com
daily-cloudcode-pa.googleapis.com
cloudaicompanion.googleapis.com
cloudresourcemanager.googleapis.com
serviceusage.googleapis.com
suno-data-uploads.s3.amazonaws.com
livekit.cloud
tripo3d.ai
tripo3d.com
canva.com
soundcloud.com
tuta.com
tutamail.com
payoneer.com
kraken.com
apify.com
resend.com
sonarworks.com
xiaomi.eu
meridianvpn.org
my.amnezia.host
speedtest.net
91.108.4.0/22
91.108.8.0/22
91.108.12.0/22
91.108.16.0/22
91.108.20.0/22
91.108.56.0/22
95.161.64.0/20
149.154.160.0/20
185.76.151.0/24
`

// DefaultTunnelDomains возвращает разобранный базовый список доменов и CIDR
// чёрного режима для свежей установки.
func DefaultTunnelDomains() []string {
	return ParseDirectDomains(DefaultBlackRoutes)
}
