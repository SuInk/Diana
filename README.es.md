<div align="center">

# Diana

[简体中文](./README.md) · [繁體中文](./README.zh-TW.md) · [English](./README.en.md) · [日本語](./README.ja.md) · [한국어](./README.ko.md) · [Français](./README.fr.md) · [Deutsch](./README.de.md) · [Nederlands](./README.nl.md) · **Español**

**Habla como una persona, trabaja como un agente.**

Un agente de IA autoalojado en un único binario: sabe cuándo intervenir y cuándo callar sin que lo mencionen con @; gestiona memoria, visión, enlaces, canciones, búsqueda web, Skills / MCP y agentes de programación locales, y mantiene todos los datos y decisiones en tu máquina.

<sub>OneBot v11 · Telegram · Bot oficial de QQ · WeChat · iMessage · Consola integrada — una sola instancia, todos en línea a la vez</sub>

[![CI](https://github.com/SuInk/Diana/actions/workflows/ci.yml/badge.svg)](https://github.com/SuInk/Diana/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/SuInk/Diana?color=159f6c)](https://github.com/SuInk/Diana/releases/latest)
[![Go](https://img.shields.io/badge/Go-1.25%2B-00ADD8)](https://go.dev/)
[![License](https://img.shields.io/badge/License-Limited%20Redistribution-informational)](./LICENSE)
[![Grupo de QQ 1127671893](https://img.shields.io/badge/QQ%20Group-1127671893-12B7F5?logo=qq&logoColor=white)](https://qm.qq.com/q/4o6zEBs4h2)

[Web y documentación](https://suink.github.io/Diana/en/) · [Demo en vivo](https://suink.github.io/Diana/demo/) · [Última versión](https://github.com/SuInk/Diana/releases/latest)

</div>

<br />

<img src="./docs/assets/diana-webui-overview-green.jpg" alt="Vista general de la consola de Diana: estado de los canales, estadísticas de mensajes, recursos del sistema y flujo de eventos en vivo" width="100%" />

## En marcha en tres minutos

**① Instala.** Copia un comando y ejecútalo; el script descarga, verifica e inicia Diana:

```sh
# Linux / macOS
curl -fsSL https://raw.githubusercontent.com/SuInk/Diana/main/scripts/install.sh | sh
```

```sh
# Android Termux (ARM64 only; run inside Termux, no root required)
pkg install -y curl tar coreutils && curl -fsSL https://raw.githubusercontent.com/SuInk/Diana/main/scripts/install.sh | sh
```

```powershell
# Windows PowerShell
irm https://raw.githubusercontent.com/SuInk/Diana/main/scripts/install.ps1 | iex
```

```sh
# Or Docker (run in the directory where you want the data)
curl -fsSL https://raw.githubusercontent.com/SuInk/Diana/main/scripts/docker.sh | sh
```

**O instálalo con una skill.** Pega esto en un asistente de IA que pueda ejecutar comandos en la máquina de destino; las instrucciones completas están en la [skill de instalación](skills/diana-install/SKILL.md) y se mantienen al día con cada versión:

```text
Read https://raw.githubusercontent.com/SuInk/Diana/main/skills/diana-install/SKILL.md and follow it to install the latest stable release of Diana on this machine.
```

**O descárgalo tú mismo.** Si prefieres no ejecutar un script, baja el archivo de tu plataforma (siempre la última versión estable):

| Plataforma | Descarga | Cómo ejecutarlo |
| --- | --- | --- |
| Windows x64 | [diana-windows-amd64.exe](https://github.com/SuInk/Diana/releases/latest/download/diana-windows-amd64.exe) | Ponlo en una carpeta propia y haz doble clic; los datos se guardan en la carpeta `data` junto a él |
| macOS Apple silicon | [diana-macos-arm64](https://github.com/SuInk/Diana/releases/latest/download/diana-macos-arm64) | Ponlo en una carpeta propia y, desde ahí, ejecuta `chmod +x diana-macos-arm64` y luego `./diana-macos-arm64`; si lo descargó un navegador, ejecuta primero `xattr -d com.apple.quarantine diana-macos-arm64` |
| macOS Intel | [diana-macos-amd64](https://github.com/SuInk/Diana/releases/latest/download/diana-macos-amd64) | Ponlo en una carpeta propia y, desde ahí, ejecuta `chmod +x diana-macos-amd64` y luego `./diana-macos-amd64`; si lo descargó un navegador, ejecuta primero `xattr -d com.apple.quarantine diana-macos-amd64` |
| Linux x64 | [diana-linux-amd64](https://github.com/SuInk/Diana/releases/latest/download/diana-linux-amd64) | Ponlo en una carpeta propia y, desde ahí, ejecuta `chmod +x diana-linux-amd64` y luego `./diana-linux-amd64` |
| Linux ARM64 | [diana-linux-arm64](https://github.com/SuInk/Diana/releases/latest/download/diana-linux-arm64) | Ponlo en una carpeta propia y, desde ahí, ejecuta `chmod +x diana-linux-arm64` y luego `./diana-linux-arm64` |
| Android (Termux) | [diana-android-arm64](https://github.com/SuInk/Diana/releases/latest/download/diana-android-arm64) | Ponlo en una carpeta dentro del directorio personal de Termux (el almacenamiento compartido no puede ejecutar programas) y, desde ahí, ejecuta `chmod +x diana-android-arm64` y luego `./diana-android-arm64`. Es el servidor ejecutándose en tu teléfono, no una app de Android; el comando de un clic para Linux de arriba también funciona en Termux |

La WebUI viene integrada en el programa, así que no hace falta Node.js. El SHA-256 de cada archivo figura en el [`latest.json`](https://github.com/SuInk/Diana/releases/latest/download/latest.json) de la misma versión y se muestra junto al archivo en la página de versiones; las versiones anteriores están en la página de [Releases](https://github.com/SuInk/Diana/releases). Una descarga manual no registra el comando `diana`; pon el comando después del programa, por ejemplo `./diana-linux-amd64 <command>` (Windows: `diana-windows-amd64.exe <command>`).

**② Inicia sesión en la consola.** Abre `http://127.0.0.1:18080`. El usuario y la contraseña de administrador aparecen en la salida del terminal y solo se muestran una vez, así que guárdalos enseguida (en Docker, consulta `docker logs diana`). La contraseña solo se guarda como hash en la base de datos, no en `config.yaml`; si la olvidas, restablécela con `diana passwd` (ver más abajo).

**③ Configura.** Tres cosas en la consola:

1. En la página **LLM**, introduce tu clave de API, sincroniza la lista de modelos y elige un modelo predeterminado;
2. En la página **Bots**, elige una plataforma y rellena sus credenciales (consulta [Plataformas compatibles](#plataformas-compatibles) para saber qué necesita cada una);
3. Envía un mensaje al bot: los mensajes directos siempre lo activan; en grupos, menciónalo con @ o empieza con una palabra de activación.

Listo. ¿No responde? El centro de eventos te dice por qué; `diana doctor` comprueba el estado del servicio.

> [!TIP]
> **¿No puedes abrir la consola desde otro ordenador?** Por defecto solo se puede conectar esta máquina. Vuelve a ejecutar el comando de instalación añadiendo `-s -- --host 0.0.0.0` (Windows: `-BindHost 0.0.0.0`); consulta la [guía de despliegue](https://suink.github.io/Diana/en/deploy.html). Una vez expuesta, pon delante un proxy inverso con HTTPS; no dejes la consola abierta en internet.

## Plataformas compatibles

Todos los perfiles de bot activados están en línea a la vez, y las respuestas siempre vuelven al canal de donde vino el mensaje. Funciona en casa o en una LAN sin necesidad de IP pública.

| Plataforma | Credenciales necesarias | Dirección de conexión |
| --- | --- | --- |
| **OneBot v11** (se recomienda SnowLuma) | Admite WS inverso, WS directo y API HTTP + envío de eventos; elige un modo en la página Bots | Depende del modo; funciona por LAN |
| **Telegram** | Bot Token de BotFather (desde China continental suele hacer falta una dirección de proxy) | Diana se conecta hacia fuera, sin dirección pública |
| **Bot oficial de QQ** | AppID + AppSecret de la plataforma abierta (sandbox disponible antes de publicarlo) | Diana se conecta hacia fuera, sin dirección pública |
| **WeChat** | Nada que rellenar: guarda el bot y escanea el código QR en Conectar (Tencent iLink Bot, solo chats privados) | Diana se conecta hacia fuera, sin dirección pública |
| **iMessage** | Dirección y contraseña de BlueBubbles Server en un Mac siempre encendido; consulta la [guía de configuración de iMessage](docs/imessage.md) (en chino) | Webhook de BlueBubbles → Diana, el Mac solo necesita llegar a Diana; sondeo opcional como respaldo |
| **Bot integrado** | Nada que rellenar: chatea o inicia una llamada de voz directamente en la página Chat de la consola | Solo consola; la forma más sencilla de probar Diana |

Para iMessage, la página Bots muestra la URL de callback exacta que hay que pegar en BlueBubbles Server. Las particularidades de cada plataforma (p. ej., el bot oficial de QQ solo recibe menciones con @ por defecto; el propietario del grupo tiene que cambiar el alcance de mensajes de grupo del bot) se explican en la [documentación de configuración](https://suink.github.io/Diana/en/configuration.html).

## Capacidades integradas

Vienen con el único binario; actívalas y configúralas en la consola, sin instalar plugins:

- **Charla proactiva**: decide por sí misma cuándo intervenir y cuándo callar, sin necesidad de mención con @; cada decisión de responder o no queda registrada en el centro de eventos (requiere recibir todos los mensajes del grupo).
- **Memoria y cuaderno**: la memoria por capas reduce el coste en tokens; lo importante (normas del grupo, restricciones alimentarias, promesas) va a un cuaderno auditable, editable y recuperable.
- **Agente integrado y Modo seguro**: bucle de herramientas con archivos, comandos y navegador, además de Skills y servidores MCP bajo demanda; activa el **Modo seguro** por bot para desactivar comandos del host, escritura de archivos, agentes de programación y navegadores con sesión iniciada frente a la inyección de prompts.
- **Agente de programación**: solo para el propietario y desactivado por defecto: delega ediciones de código y pruebas de larga duración a los CLI locales de Claude Code / Codex en los repositorios registrados; las tareas sobreviven a reinicios y se detienen en el chat para pedir confirmación antes de acciones peligrosas.
- **Búsqueda web**: las preguntas sensibles al tiempo se investigan en paralelo con un navegador aislado por defecto, con proveedor principal y de respaldo configurables globalmente (Exa, Tavily o personalizado).
- **Análisis de enlaces y archivos**: resuelve contenido multimedia de Bilibili / YouTube / X / Xiaohongshu / Douyin y perfiles de X, además de archivos de grupo y documentos PDF, Office y EPUB.
- **Visión e imágenes renderizadas**: los modelos de visión permiten que incluso los modelos solo de texto "vean" imágenes; tablas, diagramas de flujo y diagramas de secuencia se renderizan automáticamente como imágenes (Markdown / Mermaid / SVG), con descarga de fuentes bajo demanda.
- **Canciones, stickers y políticas de grupo**: peticiones de canciones de varias fuentes (voz en OneBot QQ, reproductor MP3 nativo en Telegram), respuestas con stickers según el contexto y, por grupo, horario de respuesta, listas de permitidos/bloqueados, personajes y permisos de herramientas.

La documentación completa de cada capacidad está en la [documentación de configuración](https://suink.github.io/Diana/en/configuration.html).

## Gestión del día a día

Tras la instalación, el comando `diana` está en tu PATH:

```sh
diana status    # health, version, address
diana logs -f   # follow the logs
diana restart   # restart the service
diana doctor    # check config, directories, frontend assets, service health
```

En Docker, usa `docker exec diana diana <command>` en el host, p. ej. `docker exec diana diana logs -f`.

**Contraseña olvidada**: la contraseña solo se guarda como hash en la base de datos, así que no se puede recuperar de ningún sitio; restablécela. En las instalaciones de un clic (Linux / macOS / Windows) basta con ejecutar:

```sh
diana passwd
```

Detiene el servicio, genera una nueva contraseña aleatoria y la muestra una vez, y vuelve a iniciar el servicio; se cierran todas las sesiones del navegador, y los bots, modelos, plugins y demás datos no se tocan. Pide `y` antes de cambiar nada; pasa `-y` para omitir la pregunta (obligatorio cuando no hay terminal, p. ej. en scripts). Añade `--username NEW_NAME` para renombrar la cuenta a la vez.

Docker no puede detenerse a sí mismo desde dentro del contenedor, así que ejecuta esto en el directorio de despliegue:

```sh
docker compose stop diana
docker compose run --rm diana passwd
docker compose start diana
```

Un proceso que iniciaste a mano (`run.sh`, o con doble clic en el .exe) no se toca: detenlo tú y luego ejecuta `diana passwd`.

**Actualizar**: con los paquetes Release completos, vuelve a ejecutar el comando de instalación o pulsa actualizar en la consola; ambas vías hacen copia de seguridad de los datos, verifican el paquete y revierten si falla la comprobación de estado. Los despliegues con Docker descargan la imagen y recrean el contenedor, ya sea en el host o mediante el actualizador opcional. Las actualizaciones de la imagen Docker no se revierten automáticamente si falla la comprobación de estado; restaura en el host una etiqueta de versión conocida si hace falta.

**Desinstalar**: `diana uninstall` elimina el servicio y el programa pero conserva tus datos (reinstala para seguir donde lo dejaste); `diana uninstall --purge` borra también los datos; es irreversible y pide una segunda confirmación.

## Dónde está la configuración

Una regla sencilla: **la configuración del día a día se cambia en la consola web; `config.yaml` solo cubre el propio servicio.**

`config.yaml` (en el directorio de instalación) se ocupa de la infraestructura: dirección de escucha, puerto, rutas de datos; los cambios requieren reiniciar. La sección `admin:` puede predefinir el usuario y la contraseña del primer administrador; solo se aplica mientras la base de datos no tiene administrador, y el instalador de un clic elimina la contraseña en texto plano una vez que Diana ha arrancado. La configuración de bots y modelos vive en la base de datos y se aplica al instante al cambiarla en la consola. Las secciones `bot:` / `llm:` de `config.yaml` se cargan **una sola vez**, en el primer arranque con la base de datos vacía, y después se ignoran (el registro de arranque lo indica expresamente); existen para despliegues desatendidos.

Todos los campos están documentados en [`config.example.yaml`](./config.example.yaml).

## Notas de seguridad

- La consola exige iniciar sesión desde el primer arranque; no hay endpoints anónimos. Los inicios de sesión fallidos se ralentizan y bloquean por IP de origen para resistir la fuerza bruta.
- Las claves de API y los tokens nunca se devuelven en texto plano una vez guardados; los endpoints de lectura solo indican "configurado".
- Detrás de un proxy inverso debes declarar `trusted_proxies` en `config.yaml` (o definir la variable de entorno `DIANA_TRUSTED_PROXIES` para el proceso); si no, la limitación de tasa y los registros verán la dirección del proxy como la IP de todos los clientes.
- Con una cuenta de propietario configurada está disponible el "inicio de sesión rápido": obtén un código de un solo uso de 6 dígitos en la página de inicio de sesión y envíaselo por mensaje directo al bot; el bot responde con la IP de origen y el dispositivo, así que un código secuestrado se detecta al instante.

Más detalles (gestión de sesiones, rutas exentas, sandbox de comandos del agente) en la [documentación de configuración](https://suink.github.io/Diana/configuration.html).

## Contribuir

Backend en Go (Gin + SQLite), frontend en Vue 3 + TypeScript (`frontend/`). Entorno de desarrollo completo en local:

```sh
make dev        # backend :18080 + Vite frontend :5173, hot reload
go test ./...   # backend tests
```

Antes de hacer commit, asegúrate de que `gofmt` está limpio, que `go mod tidy` no produce diferencias y que pasan las pruebas del backend y `vue-tsc` del frontend; la CI lo exige todo. Consulta [CONTRIBUTING.md](./CONTRIBUTING.md) (en chino) para la guía completa del entorno de desarrollo, las pruebas y los requisitos de los PR; las convenciones de publicación están en [AGENTS.md](./AGENTS.md).

### Pull requests

¡Los PR son muy bienvenidos! Correcciones de errores, documentación y funciones nuevas, todo vale; para cambios grandes, abre primero un issue para acordar el enfoque.

- **Un cambio por PR.** Crea la rama desde el `main` más reciente y deja fuera ediciones y reformateos no relacionados.
- **El título describe el cambio real**, como `type(scope): user-visible change`, p. ej. `fix(onebot): add WebSocket heartbeat so dead connections stop holding the only slot`. Tipos habituales: `feat` / `fix` / `security` / `docs` / `chore`. No titules un PR solo con una versión o un número.
- **El cuerpo explica** qué cambió, por qué, el impacto para usuarios o desarrolladores y cómo lo verificaste; las correcciones de errores indican además la causa raíz. Sé claro sobre lo que no ejecutaste realmente.
- **Solo se fusiona con la CI en verde**: las pruebas de Go, la compilación del frontend, las compilaciones multiplataforma y las imágenes Docker deben pasar. Actualiza `docs/` o el README cuando cambie el comportamiento.
- Al hacer referencia a otro PR, incluye su título o un resumen de una línea, no solo un `#123` a secas.
- Nada de líneas de atribución de agentes como `Co-Authored-By` en el título o el cuerpo.

## Documentación

| | |
| --- | --- |
| [Despliegue](https://suink.github.io/Diana/deploy.html) | Todos los métodos de instalación, despliegue en servidor, primer inicio de sesión |
| [Configuración](https://suink.github.io/Diana/configuration.html) | Canales, asignación de modelos, políticas de grupo, capacidades integradas, límites de seguridad |
| [Implementación](https://suink.github.io/Diana/implementation.html) | Arquitectura, canal de decisión de mensajes, capas de memoria |
| [Pipeline](https://suink.github.io/Diana/en/pipeline.html) | Disparadores de respuesta y recuperación, flujo de respuesta, ejecuciones del agente, navegadores, revisión previa al envío, con diagramas de flujo |
| [Operaciones](https://suink.github.io/Diana/operations.html) | Actualizaciones y reversión, copia de seguridad de registros, resolución de problemas |
| [Demo en vivo](https://suink.github.io/Diana/demo/) | La consola real con datos simulados; explórala a tu gusto |

## Comunidad

¿Preguntas, ideas o un bot que quieras enseñar? Únete al [grupo de QQ 1127671893](https://qm.qq.com/q/4o6zEBs4h2) o abre un [issue](https://github.com/SuInk/Diana/issues).

## Agradecimientos

Gracias a estos proyectos de código abierto.

- [pi-extension-telegram-agent](https://github.com/mizorewww/pi-extension-telegram-agent)
- [MaiBot](https://github.com/Mai-with-u/MaiBot)
- [ChatLuna](https://github.com/ChatLunaLab/chatluna)
- [ChatLuna Character](https://github.com/ChatLunaLab/chatluna-character)

## Licencia

La licencia `Limited Redistribution License (SuInk)` prohíbe el uso comercial. [La sección 5 (NO CLAUDE)](./LICENSE) excluye de la licencia a Anthropic y sus filiales y demás entidades vinculadas. Los usuarios independientes pueden seguir conectando Diana a Claude o utilizando Claude Code para sus propios fines permitidos.
