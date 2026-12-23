# Translation glossary

English in the code is the source text; Simplified Chinese (zh-CN) and the other languages are catalogs. Every
catalog uses these renderings for product terms, so the same term reads the same everywhere. The source text uses the
English column. Terms not listed follow the platform's usual wording (macOS, Windows, common terminal
and SSH software).

## Rules

- Keep `{name}` placeholders and Go verbs (`%s`, `%d`, `%v`, `%q`, `%w`, `%[1]s`) exactly; reorder them only where the
  grammar needs it (indexed verbs for Go when the order changes). The English source keeps Go verbs positional.
- Keep product and protocol names untranslated: NexTerm, SSH, SFTP, RDP, VNC, WinRM, Docker, Kubernetes, MCP, TOTP,
  Wake-on-LAN, OSC 52, tmux, zsh, fish, PowerShell, ONNX.
- Keep commands, flags, paths, keys and code (`terminal_list`, `read_screen`, `Ctrl+Alt+Shift+Esc`, `~/.ssh`) as they are.
- Punctuation and quotes follow the target language: full-width punctuation and 「」 in Chinese and Japanese, the
  language's own quotes elsewhere.
- Simplified Chinese keeps the product terms exactly as listed: 持久终端, 临时终端 and 持久终端组件.
- Interface text is short: buttons and menu items stay as short as the language allows; hints are complete sentences.
- Plural forms: a key with `{count}` may map to an object of CLDR plural forms (`one`, `few`, `many`, `other`, ...)
  for languages with plurals; `other` is required. English plurals live in the partial `en` catalog, whose `other`
  form is the source key itself.

## Terms

| English | 简体中文 | 繁體中文 | 日本語 | 한국어 | Deutsch | Français | Español | Русский |
|---|---|---|---|---|---|---|---|---|
| persistent terminal | 持久终端 | 持久終端 | 永続ターミナル | 영구 터미널 | persistentes Terminal | terminal persistant | terminal persistente | постоянный терминал |
| temporary terminal | 临时终端 | 臨時終端 | 一時ターミナル | 임시 터미널 | temporäres Terminal | terminal temporaire | terminal temporal | временный терминал |
| persistent terminal component | 持久终端组件 | 持久終端元件 | 永続ターミナルコンポーネント | 영구 터미널 구성 요소 | Komponente für persistente Terminals | composant de terminal persistant | componente de terminal persistente | компонент постоянного терминала |
| workspace | 工作区 | 工作區 | ワークスペース | 작업 공간 | Arbeitsbereich | espace de travail | espacio de trabajo | рабочая область |
| asset | 资产 | 資產 | アセット | 자산 | Asset | ressource | recurso | ресурс |
| host | 主机 | 主機 | ホスト | 호스트 | Host | hôte | host | хост |
| session | 会话 | 工作階段 | セッション | 세션 | Sitzung | session | sesión | сеанс |
| conversation | 对话（AI） | 對話 | 会話 | 대화 | Unterhaltung | conversation | conversación | диалог |
| background session | 后台会话 | 背景工作階段 | バックグラウンドセッション | 백그라운드 세션 | Hintergrundsitzung | session en arrière-plan | sesión en segundo plano | фоновый сеанс |
| tab | 标签页 | 分頁 | タブ | 탭 | Tab | onglet | pestaña | вкладка |
| split pane | 分屏 | 分割畫面 | 分割ペイン | 분할 창 | geteilter Bereich | volet divisé | panel dividido | разделённая панель |
| jump host | 跳板机 | 跳板機 | 踏み台ホスト | 점프 호스트 | Jump-Host | hôte de rebond | host de salto | промежуточный хост |
| credential | 凭据 | 憑證 | 認証情報 | 자격 증명 | Anmeldedaten | identifiants | credencial | учётные данные |
| credential vault | 凭据库 | 憑證庫 | 認証情報ボールト | 자격 증명 보관함 | Anmeldedaten-Tresor | coffre d'identifiants | almacén de credenciales | хранилище учётных данных |
| credential protection | 凭据保护 | 憑證保護 | 認証情報の保護 | 자격 증명 보호 | Schutz der Anmeldedaten | protection des identifiants | protección de credenciales | защита учётных данных |
| protection password | 保护密码 | 保護密碼 | 保護パスワード | 보호 암호 | Schutzpasswort | mot de passe de protection | contraseña de protección | пароль защиты |
| known hosts | 已知主机 | 已知主機 | 既知のホスト | 알려진 호스트 | bekannte Hosts | hôtes connus | hosts conocidos | известные хосты |
| host fingerprint | 主机指纹 | 主機指紋 | ホストフィンガープリント | 호스트 지문 | Host-Fingerabdruck | empreinte de l'hôte | huella del host | отпечаток хоста |
| device | 设备 | 裝置 | デバイス | 장치 | Gerät | appareil | dispositivo | устройство |
| device agent | 设备代理 | 裝置代理程式 | デバイスエージェント | 장치 에이전트 | Geräte-Agent | agent d'appareil | agente de dispositivo | агент устройства |
| device agent service | 设备代理服务 | 裝置代理程式服務 | デバイスエージェントサービス | 장치 에이전트 서비스 | Geräte-Agent-Dienst | service de l'agent d'appareil | servicio del agente de dispositivo | служба агента устройства |
| Devices | 设备管理 | 裝置管理 | デバイス管理 | 장치 관리 | Geräteverwaltung | Gestion des appareils | Gestión de dispositivos | Управление устройствами |
| host details | 主机详情 | 主機詳情 | ホストの詳細 | 호스트 세부 정보 | Hostdetails | détails de l'hôte | detalles del host | сведения о хосте |
| port forwarding | 端口转发 | 連接埠轉送 | ポートフォワーディング | 포트 포워딩 | Portweiterleitung | redirection de port | reenvío de puertos | проброс портов |
| disk mount | 磁盘挂载 | 磁碟掛載 | ディスクマウント | 디스크 마운트 | Laufwerkseinbindung | montage de disque | montaje de disco | подключение диска |
| quick command | 快捷命令 | 快捷指令 | クイックコマンド | 빠른 명령 | Schnellbefehl | commande rapide | comando rápido | быстрая команда |
| batch run | 批量执行 | 批次執行 | 一括実行 | 일괄 실행 | Stapelausführung | exécution groupée | ejecución por lotes | пакетный запуск |
| broadcast | 广播 | 廣播 | ブロードキャスト | 브로드캐스트 | Broadcast | diffusion | difusión | трансляция ввода |
| take over | 接管 | 接管 | 引き継ぐ | 인계 | übernehmen | reprendre la main | tomar el control | перехватить управление |
| terminal history | 终端历史 | 終端歷史 | ターミナル履歴 | 터미널 기록 | Terminalverlauf | historique du terminal | historial de terminal | история терминала |
| status rules | 状态规则 | 狀態規則 | ステータスルール | 상태 규칙 | Statusregeln | règles d'état | reglas de estado | правила состояния |
| alert | 告警 | 告警 | アラート | 경고 | Warnung | alerte | alerta | оповещение |
| quiet hours | 静音时段 | 靜音時段 | サイレント時間帯 | 무음 시간대 | Ruhezeiten | heures silencieuses | horas de silencio | тихие часы |
| read-only | 只读 | 唯讀 | 読み取り専用 | 읽기 전용 | schreibgeschützt | lecture seule | solo lectura | только чтение |
| clipboard | 剪贴板 | 剪貼簿 | クリップボード | 클립보드 | Zwischenablage | presse-papiers | portapapeles | буфер обмена |
| remote desktop | 远程桌面 | 遠端桌面 | リモートデスクトップ | 원격 데스크톱 | Remotedesktop | bureau à distance | escritorio remoto | удалённый рабочий стол |
| skill | 技能 | 技能 | スキル | 스킬 | Skill | compétence | habilidad | навык |
| memory | 记忆 | 記憶 | メモリ | 메모리 | Gedächtnis | mémoire | memoria | память |
| AI data masking | AI 信息脱敏 | AI 資訊去識別化 | AI 情報マスキング | AI 정보 마스킹 | KI-Datenmaskierung | masquage des données IA | enmascaramiento de datos de IA | маскирование данных для ИИ |
| AI block rules | AI 拦截规则 | AI 攔截規則 | AI ブロックルール | AI 차단 규칙 | KI-Sperrregeln | règles de blocage IA | reglas de bloqueo de IA | правила блокировки ИИ |
| production safety | 生产安全 | 生產安全 | 本番環境の保護 | 프로덕션 보호 | Produktionsschutz | sécurité de la production | seguridad de producción | защита продакшена |
| asset bundle | 资产包 | 資產包 | アセットバンドル | 자산 번들 | Asset-Paket | lot de ressources | paquete de recursos | пакет ресурсов |
| Account and sync | 账号与同步 | 帳號與同步 | アカウントと同期 | 계정 및 동기화 | Konto und Synchronisierung | Compte et synchronisation | Cuenta y sincronización | Учётная запись и синхронизация |
| super administrator | 超级管理员 | 超級管理員 | スーパー管理者 | 최고 관리자 | Superadministrator | super-administrateur | superadministrador | суперадминистратор |
| two-factor authentication | 两步验证 | 兩步驗證 | 二要素認証 | 2단계 인증 | Zwei-Faktor-Authentifizierung | authentification à deux facteurs | autenticación de dos factores | двухфакторная аутентификация |
| end-to-end encryption | 端到端加密 | 端對端加密 | エンドツーエンド暗号化 | 종단 간 암호화 | Ende-zu-Ende-Verschlüsselung | chiffrement de bout en bout | cifrado de extremo a extremo | сквозное шифрование |
| turn on / turn off (end-to-end encryption) | 开启 / 关闭 | 開啟 / 關閉 | オンにする / オフにする | 켜기 / 끄기 | einschalten / ausschalten | activer / désactiver | activar / desactivar | включить / выключить |
| encryption key | 加密密钥 | 加密金鑰 | 暗号化キー | 암호화 키 | Verschlüsselungsschlüssel | clé de chiffrement | clave de cifrado | ключ шифрования |
| account key | 账号密钥 | 帳號金鑰 | アカウントキー | 계정 키 | Kontoschlüssel | clé du compte | clave de la cuenta | ключ учётной записи |
| recovery key (of an ordinary account) | 恢复密钥 | 復原金鑰 | 復旧キー | 복구 키 | Wiederherstellungsschlüssel | clé de récupération | clave de recuperación | ключ восстановления |
| encrypted account | 加密账号 | 加密帳號 | 暗号化アカウント | 암호화된 계정 | verschlüsseltes Konto | compte chiffré | cuenta cifrada | зашифрованная учётная запись |
| readable data (on the server) | 可读数据 | 可讀資料 | 読み取り可能なデータ | 읽을 수 있는 데이터 | lesbare Daten | données lisibles | datos legibles | читаемые данные |
| give up (an item that is then lost) | 放弃 | 放棄 | あきらめる | 포기 | aufgeben | abandonner | renunciar | отказаться |
| approve (a device) | 批准 | 核准 | 承認 | 승인 | genehmigen | approuver | aprobar | одобрить |
| code (typed to approve a device) | 配对码 | 配對碼 | コード | 코드 | Code | code | código | код |
| short code | 短配对码 | 短配對碼 | 短いコード | 짧은 코드 | kurzer Code | code court | código corto | короткий код |
| check characters (compared, never typed) | 核对码 | 核對碼 | 確認文字 | 확인 문자 | Prüfzeichen | caractères de contrôle | caracteres de comprobación | проверочные символы |
| audit | 审计 | 稽核 | 監査 | 감사 | Audit | audit | auditoría | аудит |
| Tools | 工具 | 工具 | ツール | 도구 | Werkzeuge | Outils | Herramientas | Инструменты |
| Settings | 设置 | 設定 | 設定 | 설정 | Einstellungen | Paramètres | Configuración | Настройки |
