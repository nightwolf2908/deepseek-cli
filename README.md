# DeepSeek CLI

Agente de programación para la terminal, escrito en Go. Usa tu clave de la API de DeepSeek y trabaja en el directorio desde el que lo ejecutas: lee y edita archivos, ejecuta comandos con tu permiso y busca en la web.

Es un proyecto independiente, sin relación con DeepSeek.

<img width="1366" height="768" alt="Captura desde 2026-12-03 19-44-06" src="https://github.com/user-attachments/assets/621ee3c2-2938-45a3-a2b7-3e4f1342021e" />

*La captura corresponde a la versión anterior de la interfaz.*

## Instalación

Necesitas Linux, Go 1.26 o posterior, [ripgrep](https://github.com/BurntSushi/ripgrep) (`rg`) y una clave de DeepSeek. Son opcionales Bubblewrap (`bwrap`), para `-sandbox`, y poppler (`pdftotext`), para leer PDF.

```bash
mkdir -p bin "$HOME/.local/bin"
go build -buildvcs=false -o bin/deepseek .
install -m 755 bin/deepseek "$HOME/.local/bin/deepseek"
```

Si `deepseek` no aparece en tu terminal, añade `~/.local/bin` al `PATH`.

La primera vez, el programa te pide la clave sin mostrarla y la guarda con permisos `0600` en `~/.config/deepseek-cli/api-key`. También puedes definir `DEEPSEEK_API_KEY`.

## Uso

```bash
deepseek
deepseek --continue
deepseek -mode plan
deepseek -model deepseek-v4-pro "Explica este error"
cat build.log | deepseek "Resume los errores"
```

Con una consulta o una tubería, la respuesta va a la salida estándar y la actividad de las herramientas a la salida de errores. Si no hay una terminal donde pedir permiso, las acciones que lo necesitan se rechazan.

| Opción | Acción |
| --- | --- |
| `-model` | Modelo: `deepseek-flash` (predeterminado) o `deepseek-v4-pro`. |
| `-continue`, `-c` | Retoma la última conversación del directorio. También con una consulta. |
| `-resume`, `-r` | Abre el menú de conversaciones guardadas. |
| `-effort` | Razonamiento: `off`, `low`, `high` (predeterminado) o `max`. Más razonamiento tarda y cuesta más. |
| `-mode` | Permisos al empezar: `normal`, `aceptar-ediciones`, `plan` o `auto`. |
| `-sandbox` | Ejecuta los comandos con Bubblewrap: sin red y con escritura solo en el proyecto. |

La interfaz ocupa toda la terminal, con el cuadro de texto fijo abajo, y al salir restaura lo que tenías antes.

## Permisos

Los comandos se ejecutan **en tu sistema real**, con red y con acceso a tus archivos. Antes de cada acción ves el comando o el diff completo y decides. Cambia de modo con **Shift+Tab**:

| Modo | Ediciones | Comandos |
| --- | --- | --- |
| Normal | Pregunta | Pregunta |
| Aceptar ediciones | Automáticas | Pregunta |
| Plan | Bloqueadas hasta que apruebes el plan | Solo consultas |
| Automático | Automáticas | **Automáticos** |

- Las consultas sencillas dentro del proyecto, como `ls`, `cat archivo` o `git status`, no preguntan.
- Editar rutas fuera del proyecto o sensibles (`.env`, `.git`, `.ssh`…) siempre pregunta, también en modo automático. Leerlas también pregunta, salvo que elijas no volver a preguntar. Estas protecciones no limitan lo que hace un comando que ya autorizaste.
- «No volver a preguntar» guarda el permiso para ese proyecto en `~/.config/deepseek-cli/permissions.json`. Usa `/permissions` para retirarlo.

Los mensajes, los archivos leídos y los resultados de los comandos se envían a la API de DeepSeek. Buscar en la web y leer páginas pasa por los servidores de DeepSeek y puede generar un cargo por consulta. [Documentación de Search & Fetch](https://api-docs.deepseek.com/guides/search/)

## Atajos

| Tecla | Acción |
| --- | --- |
| `Enter` | Envía. Si está trabajando, el mensaje queda en espera. |
| `Ctrl+J`, `Alt+Enter` o `\` y `Enter` | Nueva línea. |
| `Esc` | Interrumpe el turno. Dos veces en reposo borra el texto o, si está vacío, abre `/rewind`. |
| `↑ / ↓` | Recorre los mensajes anteriores. |
| `@archivo` | Menciona un archivo del proyecto. |
| `!comando` | Ejecuta un comando tú mismo. El agente ve el resultado en el siguiente mensaje. |
| `Ctrl+O` | Muestra u oculta la salida completa de las herramientas y el razonamiento. |
| `Ctrl+V` | Pega una imagen con `deepseek-flash`. Usa `wl-paste` o `xclip`. |
| Rueda, `PgUp / PgDn` | Recorre la conversación. `Ctrl+Fin` vuelve al final. |
| Arrastrar con el ratón | Selecciona y copia texto. Usa `wl-copy` o `xclip`. |
| `Ctrl+C` dos veces | Sale. |

## Comandos

| Comando | Acción |
| --- | --- |
| `/help` | Muestra los comandos y atajos. |
| `/model` | Cambia el modelo. |
| `/effort` | Ajusta el razonamiento. |
| `/rewind` | Vuelve a un mensaje anterior y restaura la conversación, los archivos o ambos. |
| `/compact [qué conservar]` | Resume la conversación para liberar contexto. |
| `/context` | Muestra cuánto contexto se usa y en qué. |
| `/cost` | Muestra los tokens y el costo estimado. |
| `/init` | Analiza el proyecto y crea `DEEPSEEK.md`. |
| `/config` | Ajusta modelo, razonamiento, modo, tema, idioma y aislamiento. |
| `/permissions` | Muestra y retira los permisos guardados del proyecto. |
| `/tasks` | Muestra la salida de las tareas en segundo plano y las detiene. |
| `/new` | Empieza una conversación nueva. |
| `/sessions` | Retoma o elimina conversaciones de todos los directorios. |
| `/continue` | Sigue con un turno sin terminar. |
| `/exit` | Cierra el programa. |

Las conversaciones se guardan en `~/.config/deepseek-cli/sessions/`.

### Volver atrás

`/rewind` restaura los archivos que cambió el agente con sus herramientas de edición. **No deshace lo que hicieron los comandos** (`rm`, `git`, instaladores…) y no toca un archivo que cambió después por otra vía. Los originales se guardan junto a la conversación y se borran con ella. No sustituye a Git.

### Costo

`/cost` es una estimación con los precios publicados en diciembre de 2026, incluida la tarifa doble en hora punta. La cifra oficial está en tu cuenta de DeepSeek.

## Tareas en segundo plano

El agente puede dejar en marcha servidores y procesos largos mientras sigue trabajando. Interrumpir un turno no los detiene; usa `/tasks`. Todos se detienen al cerrar el programa.

## Configuración

`/config` guarda tus preferencias en `~/.config/deepseek-cli/settings.json`. Las opciones de la línea de comandos tienen prioridad.

```json
{
  "model": "deepseek-flash",
  "effort": "high",
  "mode": "normal",
  "theme": "auto",
  "language": "español",
  "sandbox": false
}
```

Temas: `auto`, `oscuro`, `claro` y `daltónico`. Los proyectos no pueden cambiar esta configuración.

## Memoria del proyecto

El agente lee estas instrucciones al trabajar, de lo general a lo específico:

1. `~/.config/deepseek-cli/DEEPSEEK.md`, para todos tus proyectos.
2. `AGENTS.md` y `DEEPSEEK.md`, desde la raíz del repositorio hasta el directorio actual.

## Desarrollo

```bash
go vet ./...
go test -race ./...
```

Los binarios no se guardan en el repositorio; publícalos en GitHub Releases.
