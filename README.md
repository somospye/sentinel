---

<img src="https://github.com/somospye/.github/blob/e0ab2bf61b679d7746e5c1114baa5f37c354d778/assets/pyebanner.png" />

Somos la comunidad hispana más grande de **programación** y **estudio** en Discord. [¡Siéntase bienvenido/a!](https://discord.gg/programacion) 😄

---

<div align="center">
  <img src="assets/logo.png" alt="Sentinel Logo" width="200" />
  <h1>Sentinel</h1>
  <p>Bot de seguridad de nuestra comunidad.</p>

  [![Discord](https://img.shields.io/discord/768278151435386900?color=5865F2&label=Discord&logo=discord&logoColor=white)](https://discord.gg/programacion)
  [![License](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
</div>

---

**Sentinel** es el Guardián de [Programadores y Estudiantes](https://discord.gg/programacion). Diseñado para ser escalable, rápido y eficiente, este bot se encarga de automatizar la moderación y mejorar la seguridad de nuestro servidor.

## Características Principales

- **Logs Detallados:** Seguimiento exhaustivo de eventos en el servidor (roles, canales, etc.).
- **Análisis de Imágenes:** Detección de scams mediante comparación de imágenes utilizando modelos de Inteligencia Artificial.

## Instalación y Uso

### Requisitos Previos
- [Go](https://go.dev/dl/) (versión 1.25.6 o superior)
- [Git](https://git-scm.com/)

### Configuración
1. Clona el repositorio:
   ```bash
   git clone https://github.com/somospye/sentinel.git
   cd sentinel
   ```
2. Configura las variables de entorno:
   ```bash
   cp .env.example .env
   # Edita el archivo .env con tu BOT_TOKEN
   ```
3. Instala dependencias:
   ```bash
   go mod download
   ```
4. Ejecuta el proyecto:
   ```bash
   go run .
   ```

### Datos y permisos

Usa una sola instancia por directorio de datos. Compose monta `./data` en `/app/data`. Antes de actualizar, detén el bot y respalda el directorio de datos completo, incluidos `config.json`, `cases/`, la actividad y las referencias; si estaban dentro del contenedor anterior, cópialas **antes de recrearlo**. Para restaurar, copia el contenido del respaldo a un directorio de datos vacío, conservando la estructura de `cases/`. Sentinel ya no lee ni escribe `config_activity.json`. Para ensayar la restauración, usa una copia de los datos, nunca dos instancias sobre los mismos archivos.

Activa el intent **Message Content** en el portal de Discord. Concede al bot solo los permisos que use: ver canales, leer historial, enviar mensajes, insertar enlaces y adjuntar archivos; gestionar mensajes, aislar o expulsar miembros para las acciones habilitadas; ver el registro de auditoría para identificar responsables. El rol de Sentinel debe estar por encima de los miembros que modera. El runtime nativo está en `runtime/`; `models/vit_nsfw.onnx` es opcional. Compilar requiere CGO y un compilador C.

En un servidor de pruebas, abre `/config estado`, elige el canal y confirma **Probar envío**. Una coincidencia visual con `assets/scam` o con el catálogo del servidor solo abre una revisión en `/casos pendientes`. No expulsa, borra, aísla ni publica el adjunto. Comprueba el mensaje original antes de intervenir.

**DeepSeek Flash (opcional y de pago).** Para filtrar falsos positivos, configura `DEEPSEEK_API_KEY` en `.env`, reinicia el bot y activa `/config ajustar deepseek-scam:True` en el servidor. Esto permite enviar imágenes coincidentes a un tercero. Consulta [qué se envía y qué ocurre si falla](CASES-OPERATIONS.md#segunda-revisión-con-deepseek). Comprueba `/config estado` y usa `False` para desactivarlo. Sin esta opción la revisión es local.

Las reglas de texto y NSFW son independientes. El detector NSFW, cuando está activado, trata como NSFW las puntuaciones de 0,7 o superiores: elimina el mensaje, aísla al miembro y avisa en el canal de sanciones con una captura pixelada. Las señales dudosas de gore, violencia, contenido sensible, NSFW ambiguo, texto y OCR pasan a revisión. `/casos pendientes` y `/casos usuario` permiten revisar o buscar sin volver a publicar el contenido. Antes de activar una política, comprueba el flujo con un moderador sin darle instrucciones y ensaya los fallos de permisos y reinicio. Restaurar archivos no recupera mensajes ni revierte expulsiones.

### Moderación de texto e imágenes

Las publicaciones y ediciones se revisan con la misma política de detección. Las nuevas señales de riesgo solicitan revisión humana, no expulsiones automáticas. Para preparar los modelos opcionales, desde la raíz **antes de construir o iniciar el bot**:

```sh
uv run --python 3.12 scripts/prepare-moderation.py
```

El script descarga y comprueba los pesos de ViT, CLIP y MiniLM multilingüe y genera los prototipos locales. No sustituye el modelo de referencias de estafas ni ONNX Runtime. Para OCR fuera de Docker instala Tesseract con `spa` y `eng`. Activa la revisión semántica local de mensajes con `/config ajustar semantica:True`; añade `ocr:True` para analizar también el texto de las imágenes. Comprueba `/moderacion estado`, mantén en revisión las categorías visuales dudosas y consulta [la guía de operación](CASES-OPERATIONS.md#moderación-y-cobertura) para activar categorías, añadir dominios y entender los límites de los indicadores.

## Contribuir

¡Las contribuciones son bienvenidas! Si quieres ayudar a mejorar Sentinel, revisa nuestra [Guía de Contribución](./contributing.md).

## Licencia

Este proyecto está bajo la [Licencia MIT](./LICENSE).

