# Аудит Claude Cage Web 2.1

## Методика

Обычный Go-набор запущен с `-count=1` на отдельных временных копиях входного `web-client` (`56bd22f9`) и upstream (`3031b31b`). Обе копии получили один и тот же собранный UI Workbench. Go 1.26.10, кеши, права запуска и `umask 022` были одинаковыми. Файлы Git и ветка `main` в сравнении не использовались для записи. После исправлений повторён полный набор, отдельно запущены оба пакета с детектором гонок, `go vet` и проверки UI.

## Проблемы и исправления

| Проблема | Изменение и проверка |
|---|---|
| После Upgrade исчезновение браузера во время ожидания владельца или подключения к Cage не обязательно отменяло работу. Gorilla выставляла дедлайн рукопожатия, но отмена после TCP dial не прерывала заблокированное чтение. | Чтение браузерного сокета начинается до захвата права ввода. Отмена доходит до HTTP-запуска и закрывает транспорт незавершённого рукопожатия. Следующий владелец допускается после закрытия двух направлений и выхода читателей. Проверены обрыв до ответа upstream, конкурирующий takeover, отзыв и истечение ожидающей сессии, отказ upstream, некорректный JSON, бинарный ввод и превышение размера кадра. |
| Запрос отзыва всех устройств мог использовать ранее проверенную сессию, удалённую во время чтения тела. Ошибка генератора токена явно не обрабатывалась. | Право отзыва проверяется под той же блокировкой, что и удаление. Обе случайные величины читаются полностью до публикации сессии. Ошибка или коллизия идентификатора дают отказ без выдачи cookie. Тесты покрывают короткое чтение, отказ второго чтения, старый cookie и CSRF после отзыва, отдельный выход и отзыв всех устройств. |
| Проверка PTY по снимку списка отделялась от фактического действия. Идентификатор PTY может быть повторно использован при завершении этапа авторизации. | Проверка актуального проекта, типа и HostInput теперь выполняется самим локальным контроллером. Поток получает конкретный объект PTY. Закрытие держит блокировку операций Cage от проверки до архивирования. Удаление объекта по идентификатору учитывает его исходную ссылку. Создание использует штатную проверку проекта в операции Cage. |
| Список проектов повторно строился для каждой проверки каталога, а при подключении и закрытии шлюз делал два предварительных запроса. | Контроллер строит каталог один раз. В приватных операциях подключения и закрытия используется проверка целевого PTY вместо повторного получения всех терминалов. |

Адаптер передаёт ограниченный набор собственных маршрутов управления и JSON, а WebSocket строится из локальной записи контроллера и проверенного идентификатора. Для операций потока и закрытия удалённый профиль или HostInput не подходят. Все браузерные сессии относятся к одному владельцу одного профиля и видят его разрешённые проекты. Идентификаторы проектов и PTY не служат удостоверением личности. Гостевой shell сохраняет границы гостя и существующие файловые разрешения Cage.

Копия действующего cookie остаётся предъявительским удостоверением до истечения срока или отзыва. TLS, `Secure`, `HttpOnly`, `SameSite=Strict`, Host, Origin и CSRF защищают разные части входа и запросов. Привязка к IP отсутствует. При отзыве прекращаются WSS и запросы, которые ещё можно отменить. Уже принятый контроллером ввод или завершённое изменение нельзя отозвать. Перезапуск `cage-web` делает недействительными все его веб-сессии.

## Длительные соединения и ресурсы

- Исходный шлюз передал данные после 65 секунд без ввода. Исправленная версия с теми же HTTP-таймаутами подтвердила 65.00 с и три ping. При отсутствии pong соединение закрыто через 50.01 с. Тест использует TLS-сервер с теми же настройками, что и бинарник. Gorilla сбрасывает транспортные дедлайны HTTP при Upgrade. HTTP сохраняет ReadHeaderTimeout 5 с, ReadTimeout 10 с, WriteTimeout 55 с и IdleTimeout 60 с. WSS использует дедлайны чтения и записи, ping каждые 20 с и предел кадров. Запуск повторной проверки доступен через `CAGE_WEB_SOAK=1 go test -run TestWebIdleAndLostConnection ./cmd/cage-web -v`.
- Клиент с ограниченным TCP-буфером перестал читать выход. Заблокированная запись привела к закрытию upstream примерно через 5.04 с, до дедлайна тестового отправителя. Проверка не требует постоянной нагрузки или бесконечной очереди.
- На четырёх тестовых потоках при 60 обновлениях панели число goroutine составило 9 → 25 → 9. HeapAlloc после принудительного GC составил 4.31 → 4.61 → 4.33 МиБ в прогоне с детектором гонок, включая тестовый контроллер. Панель ответила на 60 запросов примерно за 37 мс в loopback-тесте с заглушкой.
- В отдельном процессе `cage-web` с настоящим контроллером и заблокированным временным профилем четыре устройства сделали 80 обновлений. RSS шлюза составил 42.7 → 51.1 → 51.1 МиБ, медиана запроса 17.3 мс, максимум 47.5 мс. Это короткий замер Codex без нагрузки гостя. Через секунду после выхода сессий RSS оставался на уровне пика. В тесте потоков HeapAlloc и число goroutine вернулись близко к исходным. Для оценки долговременного RSS и потребления ресурсов Claude Code потребуется прогон с настоящими гостями.

## Результаты Go и upstream

В двух исходных полных прогонах падали `internal/appupdate`, `internal/cage` и `internal/workbench`. Единственное отличие по именам упавших тестов между двумя прогонами — `TestGuestSessionCancellationStopsTheScript`. Он отдельно воспроизвёлся в 2 из 4 повторов на upstream. Этот тест и три теста остановки процессов Claude Desktop прошли на upstream при повторе под локальным Linux subreaper. Обычная среда Codex использует `tail` в качестве PID 1, и тесты с проверкой `kill(pid, 0)` видят завершённые дочерние процессы до их подбора. Настройки системных процессов не менялись.

Workbench отвергает системный `ssh` в данном экземпляре, поскольку `/usr/bin` и `/usr/bin/ssh` имеют UID 65534, а исходная проверка требует UID 0. Ошибки подключения воспроизводятся и на исходном коммите. Тесты обновления на обоих коммитах сообщают об отсутствии ожидаемого CONNECT или о неожиданном состоянии обновления. Причина внутри механизма маршрутизации тестовых запросов отдельно не доказана. Отсутствие `/dev/fuse`, `/dev/net/tun` и `/dev/kvm` ограничивает проверку настоящего Debian 13 независимо от этих ошибок.

Целевые тесты `cmd/cage-web`, включая `-race`, и `go vet ./...` прошли. Штатные Node-проверки дали 432 теста без ошибок, успешные `lint`, `build` и `build:web`. Полный `go test -race ./internal/workbench` завершился теми же 26 ошибками верхнего уровня, что и обычный прогон Workbench после основных исправлений. Сообщений `WARNING: DATA RACE` в этом прогоне не было.

Пример отдельного виртуального хоста находится в [nginx.conf.example](../deploy/web/nginx.conf.example). Обе TLS-связи сохраняются, внутренний сертификат проверяется, входной Host не переписывается и WSS использует Upgrade. Наличие TLS проверяется по фактическому соединению. Реальный Nginx будущего VDS и Mailcow не использовались. Для внутреннего контракта терминалов собирайте оба бинарника, `cage` и `cage-web`, из одного коммита.

## Список сбоев по тестам

В итоговом `go test ./...` прошли 47 пакетов. Три пакета завершились с ошибкой. Все сбои итогового прогона воспроизведены на upstream в полном или повторном целевом прогоне. Отметки ниже обозначают исходный полный прогон, полный прогон до исправлений, итоговый полный прогон и отдельный `-race` для Workbench.

### Проверки обновлений

- `TestHostUpdateUsesProxyWithoutCageProfile` — main, до, итог.
- `TestPrivateReleaseAndMissingProxyDoNotReportCurrent` — main, до, итог.
- `TestUpdateCheckWaitsForProxyButDownloadReportsFailure` — main, до, итог.

### Проверки завершения процессов Claude Desktop

- `TestClaudeDesktopStartInterruptedLeavesNoWaitingSession` — main, до, итог.
- `TestClaudeDesktopStartReportsFailedSession` — main, до, итог.
- `TestClaudeDesktopStartReportsWindowTimeout` — main, до, итог.

### Проверки Workbench

- `TestAbandonedCodeLoginDiscardsItsUnusedProfile` — main, до, итог, race.
- `TestArchivedCLIHistoryIsNotRediscovered` — main, до, итог, race.
- `TestAttachRetriesTransientSSHWithCurrentManifest` — main, до, итог, race.
- `TestBrowserDisplaysUseTheirOwnProfileSSH` — main, до, итог, race.
- `TestBrowserUsesInstanceSSHWithHostPortOccupied` — main, до, итог, race.
- `TestCLIChannelInstallsHelperOverStandardInput` — main, до, итог, race.
- `TestCLIKeepsDefaultConfigAfterShellArchivesLogin` — main, до, итог, race.
- `TestCachedDiscoveryReuseIsBoundedAndInvalidatedByWrites` — main, до, итог, race.
- `TestClaudeSwitchUnopenedSessionWhenSourceLoggedOut` — main, до, итог, race.
- `TestClearedCLISessionReleasesTerminalFromOldHistory` — main, до, итог, race.
- `TestCodeLoginReturnsToEachInitiatingTerminal` — main, до, итог, race.
- `TestDiscoveryRunningStateUpdatesCatalogAndClearsMissingHistory` — main, до, итог, race.
- `TestGuestSessionCancellationStopsTheScript` — до, итог, race.
- `TestHostCLICancelStopsPipeGuestUnderBackpressure` — main, до, итог, race.
- `TestHostCLICloseOnDisconnectEndsOnlyOwnedSession` — main, до, итог, race.
- `TestHostCLIDetachedTerminalAcceptsDesktopInput` — main, до, итог, race.
- `TestHostCLIFirstLoginWaitsForVerifiedManagedAccount` — main, до, итог, race.
- `TestHostCLIProtocolRunsNativeArgvAndPipes` — main, до, итог, race.
- `TestInstallInProgressReachesHistoryListAndOpen` — main, до, итог, race.
- `TestPausedSessionHTTPGuestPTY` — main, до, итог, race.
- `TestProjectActionsUseExplicitDirectoryWithoutSwitchingProject` — main, до, итог, race.
- `TestProjectRemovalRefreshesExternalSessions` — main, до, итог, race.
- `TestRateLimitAfterClearFollowsCurrentSession` — main, до, итог, race.
- `TestSharedSendReceiptSurvivesReadFailure` — main, до, итог, race.
- `TestTerminalViewReusesUnchangedGuestView` — main, до, итог, race.
- `TestTokenUsageRealBridgeReadsOnlyGuestCounters` — main, до, итог, race.
