# Сборка и установка Claude Cage Web на Linux AMD64

Первые проверки рассчитаны на SSH-туннель и пользовательские службы `cage`.
Архив содержит хостовые программы и веб-интерфейс. Для рабочего окружения
потребуется отдельно собранный образ Debian 13.

## Сборка на отдельной машине или после согласования на VDS

Подготовьте чистый checkout нужного коммита `web-client`. На Linux AMD64
потребуются Git, Bash, стандартные утилиты Ubuntu (включая `flock` и
`sha256sum`), пользовательский systemd с делегированными `cpu memory pids`
и отдельный rootless Docker с драйвером systemd и cgroup v2. На целевом
сервере скрипт использует уже установленный Docker CLI 29.9.1 в
`~/.claude-cage/container-engine/tools/docker` и сокет в
`/run/user/1001/cage-container-engine/docker.sock`. Для другого непривилегированного
сборочного пользователя UID определяется автоматически. Инструменты сборки
Ubuntu устанавливать не требуется.

Запустите сборку из checkout от непривилегированного пользователя.

```bash
bash deploy/cloud/build-host-artifacts.sh
```

По умолчанию суммарный предел процессов в сборочном slice составляет 2 CPU,
3072 МиБ RAM, 256 задач и 0 байт swap. В пределах этого же slice запускаются
шаги Dockerfile и контейнер компиляции. Можно задать `CAGE_BUILD_CPUS` (1–2),
`CAGE_BUILD_MEMORY_MIB` (512–3072) и `CAGE_BUILD_PIDS` (64–512). Лимиты
применяются к сборочным процессам. Демон Docker и его cache работают отдельно,
поэтому при расчёте свободной памяти и диска оставляйте запас. Оба сборочных
скрипта используют общую блокировку на пользователя.

Образы для Go 1.26.10, Go 1.27.3 (Tailnet) и Node 24.22.3 закреплены по
проверенным AMD64 digest официальных Docker-образов. npm поступает из
закреплённого образа Node. uv 0.13.9 проверяется по SHA-256 дистрибутива
PyPI. Python 3, Bash, Git, Make, curl, tar и gzip доступны в образе
Debian 13, недостающие пакеты устанавливаются из подписанных репозиториев.
Зависимости приложения берутся из lock-файлов npm и Go, Mihomo v1.19.33
загружается и проверяется штатным скриптом Cage. Для сборки нужен исходящий
доступ к реестрам и источникам зависимостей.

Контейнер получает архив одного Git-коммита только для чтения и отдельный
каталог результатов. Контекст сборки образа включает только Dockerfile из
этого коммита. Скрипт создаёт временную сеть, запускает компиляцию с
`--cap-drop ALL` и `no-new-privileges`, затем удаляет свои контейнер, сеть,
тег сборочного образа и останавливает свой transient unit. Записи build
cache и полученные по digest базовые образы могут остаться в частном движке.
Логи и итоговые файлы сохраняются в `_output/host-artifacts/build.*/`.
При ошибке путь к логам печатается в консоли.

## Архив и перенос

В каталоге `result`, указанном после сборки, появляются
`cage-vds-amd64.tar.gz` и `cage-vds-amd64.tar.gz.sha256`. В архиве три
AMD64 ELF (`cage`, `cage-web`, `mihomo`), три HTML-страницы и ресурсы Web UI,
исходники и уведомления noVNC, лицензии Cage и Mihomo с соответствующими
исходниками Mihomo, `manifest.json` и `SHA256SUMS`. Сертификат, ключ веб-доступа
и профиль создаются отдельно на этапе установки.

Manifest фиксирует коммит, версию Cage, версии инструментов, ID образа
сборщика и версии клиента и сервера Docker. Дата внутри архива берётся из
времени коммита (`SOURCE_DATE_EPOCH`). Порядок файлов, владельцы, права и
метки времени tar нормализуются. Совпадение байтов между независимыми
сборками зависит также от фактически использованных системных пакетов и
метаданных сборочного образа.

В каталоге `result` проверьте внешний SHA-256 и скопируйте оба файла через
согласованный SSH-псевдоним пользователя `cage`.

```bash
sha256sum --strict -c cage-vds-amd64.tar.gz.sha256
scp cage-vds-amd64.tar.gz cage-vds-amd64.tar.gz.sha256 servers:~/
```

Выполните первоначальную установку из проверенного архива под пользователем
`cage`.

```bash
(
  set -euo pipefail
  cd "$HOME"
  sha256sum --strict -c cage-vds-amd64.tar.gz.sha256
  cage_unpack=$(mktemp -d)
  trap 'rm -rf -- "$cage_unpack"' EXIT
  tar -xzf cage-vds-amd64.tar.gz -C "$cage_unpack"
  cd "$cage_unpack/cage-vds-amd64"
  sha256sum --strict -c SHA256SUMS
  cat manifest.json

  cage_install="$HOME/.local/lib/cage"
  for cage_path in cage cage-web mihomo web licenses; do
    if [[ -e "$cage_install/$cage_path" || -L "$cage_install/$cage_path" ]]; then
      printf 'Файл или каталог %s уже существует. Подготовьте обновление отдельно.\n' "$cage_install/$cage_path" >&2
      exit 1
    fi
  done
  install -d -m 755 "$cage_install"
  install -m 755 bin/cage bin/cage-web bin/mihomo "$cage_install/"
  cp -R web licenses "$cage_install/"
)
```

Сверьте `git_commit` с подтверждённым коммитом. SHA-256 выявляет повреждение
файлов. Источнику архива и файла с его хешем нужно доверять.

## Подготовка гостя Debian 13

Для полного гостя используется штатный `deploy/cloud/build-guest.sh` и
бинарник `cage` из того же коммита. Скрипт проверяет rootless Docker и
systemd/cgroup v2, создаёт отдельную сеть и ограничивает сборку до 2 CPU,
4 ГиБ RAM и 512 задач. В контейнере сборки запускается systemd, используются
`/dev/fuse` и `/dev/net/tun`. Они нужны для гостя и в хостовый сборщик не
передаются. Логи пишутся в `_output/cloud-images/build.*/`. При успешной
сборке скрипт удаляет свои контейнер и сеть, оставляет итоговый образ и
экспорт. По умолчанию при ошибке сохраняет диагностический контейнер. Если
он ещё работает, хостовый сборщик остановится при проверке.

Перед сборкой убедитесь в доступности обоих устройств и наличии требуемых
ресурсов. Из известных 5,2 ГБ доступной памяти после 4 ГиБ пикового бюджета
гостя остаётся порядка 1 ГБ до учёта Docker и всплесков нагрузки Mailcow.
При отсутствии swap безопасный запас не подтверждён. Для первого полного
образа выберите отдельную машину с большим запасом памяти, теми же
архитектурой и требованиями rootless Docker.

На сборочной машине результаты гостевого билда включают `image-id`,
`cage-guest.tar` и `SHA256SUMS`. Штатный процесс удаляет созданные при сборке
ключи SSH и другие временные файлы и проверяет отсутствие аккаунтов и
браузерных секретов. После согласования перенесите эти три файла на VDS,
проверьте суммы, загрузите образ в частный движок Cage и подготовьте
`~/.claude-cage/config.json` через `cage init`, `cage container-configure`
и `cage setup`. Команды и JSON для этой отдельной операции приведены в
инструкции Cage. Для существующего профиля используется его прежняя
конфигурация. [Сборка гостя и подготовка cage-server](../cloud/README.md#安装并连接控制服务)

## Пользовательский cage-web.service

Скопируйте unit-файлы из checkout того же коммита, который указан
в manifest архива.

```bash
scp deploy/cloud/cage-server.service deploy/web/cage-web.service servers:~/
```

Перед установкой убедитесь, что `cage-server.service` установлен для того
же пользователя и профиля. Для первой установки используйте копию
`"$HOME/cage-server.service"` в инструкции подготовки Cage выше.
При нестандартном пути согласуйте параметр
`-config` с `CLAUDE_CAGE_CONFIG` в службе Cage.

Создайте тестовый сертификат и отдельный ключ доступа под пользователем
`cage`, когда начнётся согласованная установка.

```bash
(
  set -euo pipefail
  umask 077
  cage_web_conf="$HOME/.config/cage-web"
  install -d -m 700 "$cage_web_conf"
  for cage_path in tls.key tls.crt access-key; do
    [[ ! -e "$cage_web_conf/$cage_path" && ! -L "$cage_web_conf/$cage_path" ]]
  done
  openssl req -x509 -newkey rsa:3072 -sha256 -nodes -days 7 \
    -subj '/CN=localhost' -addext 'subjectAltName=DNS:localhost' \
    -keyout "$cage_web_conf/tls.key" -out "$cage_web_conf/tls.crt"
  openssl rand -hex 32 > "$cage_web_conf/access-key"
)
install -d -m 700 "$HOME/.config/systemd/user"
install -m 644 "$HOME/cage-web.service" "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
```

Эти команды копируют unit и перечитывают его. Отдельно согласованный
пробный запуск выполняется через `systemctl --user start cage-web.service`.
Unit зависит от `cage-server.service` и может запустить его как зависимость,
поэтому перед пробным запуском должна быть готова конфигурация Cage.

С клиентской машины скопируйте **только публичный сертификат** через
проверенный SSH и откройте туннель. Явная локальная привязка удерживает
локальный порт на loopback.

```bash
scp servers:~/.config/cage-web/tls.crt ./cage-web-localhost.crt
ssh -N -o ExitOnForwardFailure=yes -L 127.0.0.1:18443:127.0.0.1:18443 servers
```

Базовая форма туннеля — `ssh -L 18443:127.0.0.1:18443 servers`. Открывайте
`https://localhost:18443/`: сертификат выдан для `localhost`, а
`-host localhost:18443` проверяет имя и порт запроса. Для проверки TLS
используйте `curl --cacert ./cage-web-localhost.crt https://localhost:18443/`.
В тестовом браузере доверьте этот сертификат через средства клиента.
Вход выполняется ключом из отдельного файла `access-key`. Проверки
сертификата, Host и Origin оставляются включёнными.

Туннель использует существующий SSH. Порты 80/443, DNS и Nginx Mailcow
для первой проверки остаются в текущей конфигурации.
