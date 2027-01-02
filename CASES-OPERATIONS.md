# Case review operations

A scam reference match always triggers an immediate kick and cleanup, without review; the sanctions log includes the whole image, reduced to 1280 px, as evidence. Any NSFW score of 0.7 or higher is deleted, without any timeout, and the result is sent to the sanctions log with a blurred evidence image behind a spoiler. The same message in three or more channels is removed and the member is isolated, whether or not the scam is registered (see «Campañas en varios canales»). Ambiguous visual signals, gore/violence/sensitive indicators, text/OCR suspicions and incomplete analyses are review-only, without a confirmation button. Review mode records metadata only (case/message ID, guild ID, user ID, reason, status, reviewer, timestamps and result, plus the unregistered links of a campaign and what staff decided about them); it does not persist message text, detailed detection output or image evidence. The optional evidence attached to a Discord log is generated for that notice and is not stored in the case files. Confirm performs a kick only, never message deletion or purge. Viewing/discarding requires current kick permission; confirmation additionally verifies the current bot and moderator role hierarchy. Discord can still reject an operation if roles change after the check.

Case files are stored per guild in the configured cases directory. Completed cases older than 90 days are removed on a subsequent write to that guild; pending and executing cases are retained indefinitely. Protect and back up this directory with the rest of the bot data. No periodic cleanup is performed.

Before any kick, the case is durably marked `executing`. An interrupted process or failed persistence after the Discord request leaves an uncertain result and will never automatically retry. Check Discord membership and audit logs before manually resolving such a case, with the bot stopped and after backing up the guild file. Likewise, a leftover `<guild>.lock` indicates interrupted access: stop all bot instances, verify none still use the directory, then remove that lock. Do not delete a lock while any instance may be active. Failed kicks require operator investigation; they are not retried automatically. A missing notification channel or failed log send does not remove a pending case; use `/casos pendientes`.

## Moderación y cobertura

### Preparación y ensayo

1. Mantén una sola instancia escritora y haz copia de los datos. Con el bot detenido, ejecuta `uv run --python 3.12 scripts/prepare-moderation.py` desde la raíz. El script usa revisiones y hashes SHA-256 fijos de [ViT NSFW](https://huggingface.co/onnx-community/vit-base-nsfw-detector-ONNX), [SSCD](https://huggingface.co/chadloder/sscd-onnx), [CLIP](https://huggingface.co/Xenova/clip-vit-base-patch32) y [MiniLM multilingüe](https://huggingface.co/Xenova/paraphrase-multilingual-MiniLM-L12-v2); revisa sus condiciones antes de distribuirlos. No reemplaza pesos distintos. Conserva juntos `models/vit_nsfw.onnx`, `models/sscd.onnx`, `models/clip_safety.onnx`, `models/clip_safety.json`, `models/semantic.onnx` y `models/semantic.json`. El tokenizador original `models/semantic-tokenizer.json` solo se necesita al preparar los datos. Compose monta `./models` sobre la carpeta de la imagen. Python no es necesario en ejecución.
2. Comprueba `tesseract --list-langs` (`spa` y `eng`), el modelo de referencias de estafas y ONNX Runtime. Inicia el bot y verifica `/moderacion estado` y el canal de avisos en `/config estado`. «Listo» comprueba disponibilidad técnica, no precisión ni que el catálogo contenga ejemplos adecuados.
3. En un servidor de ensayo, habilita las opciones del detector que quieras probar: `/config ajustar nsfw-detection:True gore:True violencia:True sensible:True ocr:True semantica:True`. Son independientes y están desactivadas por defecto. Las coincidencias de scam y las puntuaciones NSFW de 0,7 o más se aplican directamente; las demás señales visuales y de texto quedan en revisión. Desactiva las categorías opcionales con `False` si hay problemas de capacidad; quitar los modelos sin desactivar las categorías deja análisis incompletos.
4. Envía texto de prueba y un adjunto estático inocuo, edítalo y comprueba los contadores, los avisos y `/casos pendientes`. No uses material dañino para probar la instalación. Para una regresión local usa `go test -count=1 -tags native -v ./...` y comprueba que no se omitan los ensayos de los modelos y OCR.

### Qué se revisa

- Se evalúan las publicaciones y ediciones aceptadas de usuarios sujetos a moderación. Se cuentan los adjuntos identificados como imágenes y las imágenes que Discord muestra de un enlace, leídas siempre desde su proxy; no los vídeos. Las animaciones que no se pueden analizar por completo se derivan a revisión. Si en una edición parcial no se puede verificar la identidad, se avisa y no se atribuye una infracción.
- Las reglas históricas de texto conservan su respuesta. Para revisión se combinan normalización Unicode, reglas de intención en español e inglés, enlaces, repetición entre autores del mismo servidor, texto OCR y comparación visual. Para reputación local añade `scam-domains.txt` junto a `config.json`: un dominio por línea sin esquema ni ruta, comentarios con `#`. Se incluyen subdominios; la lista se carga al iniciar, es común a la instancia y no se visitan los destinos. Ejemplo para ensayo: `ejemplo.invalid`.
- `/config ajustar semantica:True` activa MiniLM para publicaciones y ediciones. Con `ocr:True` también analiza el texto extraído por Tesseract. Compara vectores de significado con ejemplos de solicitudes fraudulentas y controles (advertencias, consultas legítimas) en español e inglés. La similitud no es una probabilidad: solo abre una revisión, nunca autoriza una expulsión. No se envía texto a servicios externos. Calibra con ejemplos de la comunidad antes de generalizar.
- `/moderacion estado` cuenta intentos de inferencia semántica sobre texto no vacío, incluido OCR, no mensajes únicos. Se procesan hasta 16 ventanas solapadas y dos inferencias simultáneas. Si se supera la capacidad o falta el modelo solicitado, se notifica el análisis incompleto y se deriva a revisión. Desactiva `semantica` si el modelo no está instalado.
- CLIP compara con prototipos de gore, violencia, contenido sensible y controles neutrales. Es un detector de similitud sin entrenamiento específico en esta comunidad; no interpretes sus márgenes como probabilidades. Solo se señala una categoría cuando supera al control neutral por un margen positivo de `0,02`; se prioriza gore sobre violencia y sensible para que una categoría amplia no oculte otra más grave. Una aproximación al control neutral ya no crea una revisión. ViT clasifica NSFW y la acción automática se aplica desde 0,7; no determina edad ni contexto. Las coincidencias con referencias de scam y las puntuaciones NSFW de 0,7 o más conservan su acción automática; las señales ambiguas no permiten expulsar con un clic. Una edición invalida la confirmación pendiente de la versión anterior incluso si solo se recibe la marca de edición o no se puede verificar el autor.
- Dos plazas de procesamiento compartidas y hasta 16 trabajos en espera. Se reintenta una vez la descarga o inferencia fallida. La caché en memoria separa servidor y política; no guarda imágenes ni resultados incompletos. Los registros de `analysis/` contienen solo identificadores y cantidad de imágenes. Al reiniciar se reconcilian como revisión, sin repetir sanciones. Investiga los registros ilegibles y los errores de escritura. Los avisos técnicos repetidos se limitan a uno por motivo y servidor cada cinco minutos.

### NSFW y OpenAI

Con `nsfw-detection:True`, una imagen NSFW se borra y se registra en el canal de sanciones, difuminada y como spoiler. No se aísla ni se expulsa al miembro, salvo que el mismo mensaje incumpla otra regla.

OpenAI es opcional. Con `/config ajustar nsfw-detection:True openai:True` decide OpenAI (`omni-moderation-latest`, gratis y con límites por minuto y por día) y el modelo local solo actúa si no responde.

| | Borra y registra | Abre un caso |
|---|---|---|
| OpenAI | Si lo marca como sexual o puntúa 0,5 o más | De 0,3 a 0,5 |
| Modelo local (reserva, o sin OpenAI) | 0,7 o más | De 0,35 a 0,7 |

- **Claves:** `OPENAI_API_KEY` y, si quieres, `OPENAI_API_KEY_2` en el `.env`; reinicia el bot al cambiarlas. Si la primera falla se prueba la segunda, y el modelo local solo decide si fallan las dos. Dos claves de la misma organización comparten sus límites.
- **Qué se envía:** todas las imágenes que el bot analiza en ese servidor, salvo las estafas ya conocidas, reducidas a 1280 px. Nunca textos, nombres, identificadores ni enlaces. Avisa de este uso en las normas del servidor.
- **Caídas:** tras un límite, un error o 4 segundos sin respuesta, la clave que falló no se usa durante el tiempo que indique OpenAI (un minuto si no lo dice; una hora si rechaza la clave). `/moderacion estado` muestra «en pausa» si no queda ninguna clave y cuántas consultas se completaron.
- **Prueba en la terminal:** `./sentinel nsfw foto.jpg carpeta/` muestra qué haría el bot, sin conectarse a Discord. Con `--local` decide el modelo local, como en una caída.

OpenAI pide no enviar a este servicio material que se sospeche de abuso sexual infantil. Si tu comunidad tiene ese riesgo, no actives `openai`.

### Campañas en varios canales

Un mismo mensaje en varios canales es la señal principal de una cuenta robada. Sentinel recuerda por miembro y servidor los mensajes y las ediciones de los últimos 15 minutos, solo como huellas y en memoria, y los compara aunque la estafa no esté registrada:

| Situación en 15 minutos | Respuesta |
| --- | --- |
| El mismo mensaje en 3 o más canales: mismo texto (20 letras o más, o con algún enlace), mismos 2 o más enlaces, mismas imágenes o mismos archivos | Borra todas las copias, aísla al miembro y deja un solo caso |
| Mensaje de hasta 5 caracteres, sin adjuntos ni enlaces, editado para añadir 2 o más imágenes o enlaces en 2 canales, y 3 canales en total si se suman los puntos iguales sin editar | Lo mismo, y borra también los puntos que faltaban por editar |
| Esa edición en menos canales | Revisión |
| Solo puntos, un texto de 12 a 19 letras, un único enlace con textos distintos o una sola imagen parecida, en 3 o más canales | Una revisión por ráfaga, sin sanción |
| Una imagen o un enlace de la lista de estafas, aunque sea en un solo mensaje | Imagen: expulsión y purga. Enlace: borrado y aislamiento de 7 días |

- El aislamiento dura 7 días si el mensaje lleva archivos o enlaces y 24 horas si es solo texto. Las copias que llegan después se borran y se suman al mismo caso.
- Los enlaces se reconocen entre `<>`, como `[texto](enlace)`, con `hxxp`, con `www.`, sin `https://` en invitaciones de Discord, Telegram y acortadores, y con parámetros de seguimiento distintos. Los GIF y los enlaces a mensajes de Discord no cuentan.
- No cuentan como repetición los saludos cortos, los emojis ni las menciones. Quien tiene el rol `MOD_ID` puede repetir un anuncio: solo abre una revisión. Los bots y el rol `ADMIN_ID` quedan fuera.
- El punto inicial se recuerda 24 horas; al reiniciar el bot se olvida, y una edición posterior de ese mensaje ya no cuenta como cebo.
- Una edición cuya identidad no se puede verificar nunca autoriza la sanción. Si no se puede guardar el caso, tampoco se sanciona.
- Un mensaje reenviado se analiza igual, pero por sí solo únicamente abre una revisión, porque puede ser un aviso al equipo. Reenviado a 3 canales cuenta como campaña.

### Guardar una estafa nueva

Si la campaña no estaba registrada, el aviso muestra hasta 4 imágenes (ocultas como spoiler) y los enlaces, con dos botones para quien puede usar `/add-scam`:

- **Guardar como estafa** añade esas imágenes al catálogo del servidor y los enlaces a `references/<guild>/links.json`. Se guarda el dominio completo; en sitios compartidos, como `discord.gg`, `bit.ly` o `youtube.com`, solo la dirección exacta. Desde ese momento basta con un mensaje.
- **No es estafa** no guarda nada y cuenta el caso como falso positivo. La sanción no se retira sola: quita el aislamiento desde el perfil del miembro.

Solo vale la primera decisión, que queda en el caso. Las imágenes sexuales no se muestran ni se guardan. Para quitar un enlace guardado, detén el bot y edita `links.json`.

### Imágenes que el bot no puede ver

1. Se admiten hasta 10 MB y 12,6 megapíxeles. Si falla la descarga o el formato, se prueba la copia JPEG reducida que genera Discord y se reintenta una vez. De una animación solo se ve un fotograma, así que también queda en revisión.
2. Si sigue sin verse, se usa lo que se sabe sin abrirla: el mismo archivo en varios canales (tamaño, dimensiones y tipo), el punto editado, el texto y las etiquetas de contenido explícito, gore o autolesión que pone Discord, si la categoría está activada. Esas etiquetas solo abren una revisión.
3. Nunca se sanciona a alguien solo porque su imagen no se pueda leer. El aviso «No pude ver una imagen» dice el motivo y lleva al mensaje, y el caso queda en `/casos pendientes`. Si es una estafa, guárdala con `/add-scam`.

### Copias de una estafa conocida

Con `models/sscd.onnx`, una similitud de 0,75 o más con el catálogo equivale a una coincidencia (expulsión); entre 0,50 y 0,75 abre una revisión. Si la imagen completa se parece poco, se miran cinco zonas para encontrar la estafa dentro de otra captura. En la medición de referencia, 520 capturas y fotos normales no pasaron de 0,39. Sin el modelo se mantiene la comparación anterior, que solo reconoce copias casi idénticas; `/moderacion estado` indica si está listo.

### Estadísticas

`/moderacion estadisticas` muestra, solo a quien lo pide y con permiso de expulsión, las estafas frenadas en 7, 30 o 90 días: evolución, tipo de detección, mensajes borrados, sanciones, canales más afectados y revisiones del equipo. «Repetidos» es el mismo mensaje en varios canales; «Spam» incluye menciones masivas y el resto de reglas. Los días son completos, de medianoche a medianoche en la hora del servidor donde corre el bot, e incluyen hoy. Los números salen de los casos guardados, así que no van más allá de 90 días. Una sanción marcada como «no es estafa» no cuenta como estafa. Los casos anteriores a esta versión no guardaban cuántas copias borró una campaña, y cuentan un solo mensaje.

### Iconos de los avisos

Al arrancar, y sin detener la moderación, el bot sube a su propia aplicación los iconos de `assets/emojis` que falten (no ocupan huecos del servidor). Hay una versión por color, para que el icono coincida con el borde del aviso. Si Discord los rechaza, usa emojis normales. Sobre el icono de estafa, lee `assets/emojis/NOTICE-scam.txt`.

### Indicadores y reportes

`/moderacion estado` muestra por servidor eventos procesados desde el arranque, pendientes, errores y proporción de análisis completados sobre solicitados por detector (incluye resultados de caché). Los recuperados corresponden a trabajos de una ejecución anterior. Una cobertura del 100 % no mide aciertos ni eventos que Discord no entregó.

Usa `/moderacion reportar mensaje:<ID> tipo:<Falso positivo|Falso negativo>` con permisos actuales de expulsión. Un nuevo reporte del mismo mensaje corrige el anterior. Los reportes no sancionan ni entrenan modelos; `cases/<guild>.feedback.json` contiene solo identificadores, evaluación y fecha, con ventana de 90 días. Compara las decisiones con una muestra etiquetada independiente antes de cambiar la política: los reportes voluntarios no miden por sí solos la tasa de error.
