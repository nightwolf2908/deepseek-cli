# DeepSeek CLI

Chat y agente de programación para la terminal, escrito en Go. Usa tu clave de la API de DeepSeek y trabaja en el directorio desde el que lo ejecutas. La interfaz está en inglés.

<img width="1366" height="768" alt="Captura desde 2026-12-03 19-44-06" src="https://github.com/user-attachments/assets/621ee3c2-2938-45a3-a2b7-3e4f1342021e" />

## Instalación

Necesitas Linux, Go 1.25 o posterior y una clave de DeepSeek. Para ejecutar comandos en modo Agent necesitas Bubblewrap (`bwrap`). La búsqueda en el proyecto usa `rg` y las consultas de cambios usan `git`.

Desde la raíz del proyecto:

```bash
mkdir -p bin "$HOME/.local/bin"
go build -buildvcs=false -o bin/deepseek .
install -m 755 bin/deepseek "$HOME/.local/bin/deepseek"
```

Si `deepseek` no aparece en tu terminal, puedes ejecutar `./bin/deepseek` directamente o añadir `~/.local/bin` al `PATH`.

```bash
export PATH="$HOME/.local/bin:$PATH"
```

La primera vez, el programa te pide la clave. La entrada es visible mientras escribes. La clave se guarda con permisos `0600` en `~/.config/deepseek-cli/api-key` y se reutiliza automáticamente. Si tienes configurada la variable `XDG_CONFIG_HOME`, se usa ese directorio como base.

Quien descargue el binario deepseek-linux-amd64 puede instalarlo así, desde la carpeta donde lo descargó:

mkdir -p ~/.local/bin
install -m 755 deepseek-linux-amd64 ~/.local/bin/deepseek

install copia el archivo, lo renombra a deepseek y le da permisos de ejecución. Después pueden borrar el archivo descargado y el comando seguirá funcionando, siempre que ~/.local/bin esté en su PATH.

## Uso

```bash
deepseek
deepseek -agent
deepseek -model deepseek-v4-pro "Explain this error"
cat build.log | deepseek "Summarize the build errors"
```

El modelo predeterminado es `deepseek-flash`. Usa `/model` para elegir entre Flash y Pro durante la ejecución. Puedes iniciar Agent desde cualquier directorio, incluida tu carpeta personal. El prompt indica si estás en `[Chat]` o `[Agent]`.

La interfaz interactiva se abre a pantalla completa dentro de la terminal y restaura la vista anterior al salir. Muestra los bloques de código con color. Cuando el prompt vuelve a estar disponible, puedes revisar respuestas largas con la rueda del ratón o con **PgUp / PgDn**. Pulsa **Esc** para volver al final. Las consultas por tubería conservan el texto original.

Usa **← / →** para mover el cursor dentro del prompt y **Retroceso** o **Supr** para editar. Para copiar una respuesta, selecciona el texto con el ratón y usa el atajo de tu terminal, normalmente **Ctrl+Shift+C**.

DeepSeek responde en español por defecto. Puedes pedirle que responda en otro idioma.

Con `deepseek-flash`, copia una imagen y pulsa **Ctrl+V** en el prompt. Verás `{image}` antes del texto. Pulsa **Enter** para enviarla o **Retroceso** al principio del texto para quitarla. Se admite una imagen PNG, JPEG, WebP o GIF por mensaje. El pegado usa `wl-paste` en Wayland o `xclip` en X11. Las imágenes enviadas se guardan con la conversación local.

- **Chat** responde a tus mensajes. El modelo no puede abrir archivos por su cuenta, ejecutar comandos ni realizar acciones en tu equipo. Si pasas un archivo por una tubería, su contenido forma parte de la consulta.
- **Agent** lee el `AGENTS.md` del directorio actual, busca y edita archivos del proyecto, aplica parches en varios archivos y consulta el estado y los cambios de Git. También puede generar PDF de texto sencillo sin herramientas externas. Por ejemplo, pídele `Create secretos.pdf containing the word secretos.`

El agente aplica ediciones solicitadas y ejecuta comprobaciones predefinidas de forma automática. Para otros comandos pide autorización por alcance (solo lectura o escritura) y la recuerda en Agent hasta cambiar de conversación, volver a Chat o cerrar la CLI. Los comandos se ejecutan en un sandbox sin red y el proyecto se monta en solo lectura por defecto. Si un comando necesita guardar un archivo, como un libro `.xlsx`, la aprobación indica que podrá escribir en el directorio desde el que abriste Agent. El archivo queda disponible en ese directorio después de ejecutar el comando. `/tmp` es temporal y se reinicia con cada comando. Las herramientas de shell que están fuera del `PATH` del sandbox pueden estar disponibles en tu terminal normal.

Los mensajes y los resultados de las herramientas que el agente necesita para trabajar se envían a la API de DeepSeek.

En Agent también puedes pedirle que busque información actual. Por ejemplo, `Busca en la web las últimas novedades de Go y cita las fuentes oficiales`. La búsqueda usa la misma clave y llama a la API Search de DeepSeek, que puede generar un cargo por consulta exitosa. [Documentación de Search & Fetch](https://api-docs.deepseek.com/guides/search/)

## Comandos

Escribe `/` para abrir el menú. Usa **↑ / ↓** para moverte, **Enter** para ejecutar el comando seleccionado o sigue escribiendo para filtrar.

| Comando | Acción |
| --- | --- |
| `/help` | Muestra los modos y comandos. |
| `/agent` | Entra en modo Agent. |
| `/chat` | Vuelve a modo Chat. |
| `/model` | Muestra el modelo activo y permite cambiarlo con las flechas y Enter. |
| `/new` | Inicia una conversación nueva. |
| `/sessions` | Lista, retoma y elimina conversaciones de todos los directorios. |
| `/continue` | Continúa un turno incompleto del agente. |
| `/exit` | Cierra el programa. |

En `/sessions`, cada fila muestra un título breve y la fecha de actualización. El selector también muestra la carpeta de la sesión seleccionada. Al retomar una sesión, Agent usa su carpeta guardada. Si una sesión antigua se abre desde otro directorio y carece de esa información, se abre en Chat. Usa **↑ / ↓** para navegar, **Enter** para retomar, **d** y luego **y** para eliminar, y **q** para volver. Eliminar una sesión borra su conversación guardada y conserva los archivos del proyecto.

## Sesiones y recuperación

Las conversaciones interactivas se guardan localmente por directorio en `~/.config/deepseek-cli/sessions/`. Durante una tarea, el agente registra el estado antes y después de cada herramienta y resume el contexto antiguo cuando crece. Pulsa **Ctrl+C** para detener el turno y usa `/continue` para retomarlo. Si cerraste el binario, abre primero la conversación desde `/sessions`.

## Comprobar la instalación

Ejecuta `deepseek -h` para comprobar que el binario está en el `PATH`. Para probar Bubblewrap, abre `deepseek -agent` y pídele `Run pwd in the sandbox and show me the output.` El comando debe devolver `/project` dentro del sandbox.
