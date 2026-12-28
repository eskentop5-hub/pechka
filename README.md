# Печка

Домашний сервер Minecraft Java с модами для Windows. Запускает сервер на твоём компьютере и даёт адрес, по которому заходят друзья. Роутер настраивать не нужно.

**Скачать:** [сайт Печки](https://eskentop5-hub.github.io/pechka/) · ранняя версия 1.0

- Fabric, Forge, NeoForge и обычный сервер, Minecraft от 1.12.2
- поиск модов на Modrinth вместе с зависимостями
- адреса через e4mc и bore.pub, поддержка Radmin VPN и домашней сети
- страница для друга, где он скачивает те же моды
- белый список с кнопкой «Пустить», автозапуск после падения, копии мира

Собрать самому: в папке `source` выполнить `go build -o Pechka.exe .` (Go 1.24 или новее).

Туннели: протокол [bore](https://github.com/ekzhang/bore) (MIT) и мод [e4mc](https://github.com/vgskye/e4mc-minecraft-architectury) (MIT). Шрифты Golos Text и Kelly Slab, лицензия OFL.

Печка не является официальным продуктом Minecraft, не одобрена Mojang или Microsoft и не связана с ними.
