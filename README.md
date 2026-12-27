# 📚 Liberated Manuals Downloader

> 🐢 A polite, resumable Go downloader for the PDF manuals listed on [liberatedmanuals.com](https://www.liberatedmanuals.com/all.mpl), with a Bash script that compresses and uploads them.

![Go](https://img.shields.io/badge/Go-1.21%2B-00ADD8?logo=go&logoColor=white)
![Bash](https://img.shields.io/badge/Bash-4.4%2B-4EAA25?logo=gnubash&logoColor=white)
![License](https://img.shields.io/badge/License-MIT-yellow)

According to the site, these manuals are US Federal Government publications that are not subject to copyright. The list covers Army manuals on vehicles, aircraft, generators, parachutes, calibration procedures and more.

## 📑 Contents

- [🌍 Why this data matters](#-why-this-data-matters)
- [🗂️ What is in the collection](#️-what-is-in-the-collection)
- [🙋 How anyone can use this data](#-how-anyone-can-use-this-data)
- [🏘️ Improving your community](#️-improving-your-community)
- [⚠️ Use it safely and responsibly](#️-use-it-safely-and-responsibly)
- [✨ Features](#-features)
- [🚀 Quick start](#-quick-start)
- [⚙️ How it works](#️-how-it-works)
- [🚦 Rate limits and retries](#-rate-limits-and-retries)
- [🔧 Configuration](#-configuration)
- [🖥️ Reading the logs](#️-reading-the-logs)
- [📦 Compress and upload](#-compress-and-upload)
- [🩺 Troubleshooting](#-troubleshooting)
- [📄 License](#-license)

## ✨ Features

|     | Feature                    | Details                                                         |
| --- | -------------------------- | --------------------------------------------------------------- |
| 🔁  | Resumable                  | Files already in `PDFs/` are skipped with no request            |
| 🧹  | No duplicates              | Each link is downloaded once                                    |
| 🛡️  | Safe writes                | A file gets its final name only when complete                   |
| 🔍  | PDF check                  | Responses that don't start like a PDF are rejected              |
| 🐢  | Polite                     | One download at a time, at least 73 seconds apart               |
| ⏱️  | Timeouts                   | A stalled network can't hang the program                        |
| 🏷️  | Name clashes               | Different links with the same file name get a short hash prefix |
| 🪵  | Debug logging              | Everything is printed to the console                            |
| 📦  | No third-party Go packages | Standard library only                                           |

## 🚀 Quick start

> 🧲 **Want the whole collection?** Use the site’s [torrents](https://www.liberatedmanuals.com/torrents/). The site recommends them, and they avoid the download limit.

```bash
git clone https://github.com/PrajwalKoirala638/liberatedmanuals-com-documentation.git
cd liberatedmanuals-com-documentation
go run main.go
```

Press **Ctrl+C** to stop. Run the same command from the same folder to resume.

> ⏳ **Plan for a long run.** The list had 4,792 unique PDFs on 27 December 2026. At 73 seconds each, that is at least **97 hours (about 4 days)**, plus any throttle waits.

## ⚙️ How it works

```mermaid
flowchart TD
    A[🌐 Fetch all.mpl] --> B[🔗 Collect PDF links]
    B --> C[🧹 Remove duplicates]
    C --> D{📁 Already saved?}
    D -- Yes --> E[⏭️ Skip]
    D -- No --> F[⬇️ Download to .part file]
    F --> G{✅ Complete PDF?}
    G -- Yes --> H[💾 Rename into PDFs/]
    G -- No --> I[🔁 Retry or report failure]
```

## 🚦 Rate limits and retries

The site allows **6 manuals per minute** and **50 per hour**.

| Situation                          | What happens                                  |
| ---------------------------------- | --------------------------------------------- |
| 🟡 Throttle message or HTTP 429    | Waits 2 minutes and retries until it succeeds |
| 🕐 Hourly limit message            | Waits 15 minutes and retries                  |
| 🟠 HTTP 403                        | Retries up to 3 times, 2 minutes apart        |
| 🔴 3 files in a row still refused  | Waits 15 minutes and tries them again         |
| 🛑 4 long waits without a download | Stops                                         |
| 🌩️ Network error, HTTP 408 or 5xx  | Up to 3 attempts with a growing delay         |
| ❌ HTTP 404 or a non-PDF response  | Reported as failed, not retried               |

🙏 Please don't shorten the delays or add parallel downloads. It strains the website and can get you blocked.

## 🔧 Configuration

Edit the constants at the top of `main.go`:

| Constant          | Default | Meaning                             |
| ----------------- | ------- | ----------------------------------- |
| `outputDirectory` | `PDFs`  | Download folder                     |
| `requestInterval` | 73 s    | Gap between request starts          |
| `maximumAttempts` | 3       | Attempts for temporary errors       |
| `connectTimeout`  | 15 s    | Connect and TLS handshake limit     |
| `headerTimeout`   | 30 s    | Wait for response headers           |
| `idleTimeout`     | 60 s    | Longest pause with no data          |
| `requestTimeout`  | 30 min  | Total limit per request             |
| `throttleDelay`   | 2 min   | Wait after a throttle or 403        |
| `hourlyDelay`     | 15 min  | Wait after the hourly limit message |
| `blockedDelay`    | 15 min  | Wait after repeated refusals        |

## 🖥️ Reading the logs

| Message                          | Meaning                                        |
| -------------------------------- | ---------------------------------------------- |
| `links processed`                | How many unique and duplicate links were found |
| `downloaded`                     | ✅ File saved                                  |
| `skipping existing file`         | ⏭️ Already on disk                             |
| `server is limiting us, waiting` | ⏳ Pausing before a retry                      |
| `server refused`                 | 🚫 Shows the start of the server's 403 reply   |
| `download failed`                | ❌ The error and URL follow                    |
| `finished`                       | 📊 Totals: found, downloaded, skipped, failed  |

The program exits with code `1` if it was interrupted or any download failed.

## 📦 Compress and upload

`upload.sh` watches the repository, compresses new or changed PDFs, then commits and pushes them.

**Requirements:** Bash 4.4+, Git with an upstream branch, Ghostscript, QPDF and standard Linux tools. On Ubuntu:

```bash
sudo apt install git ghostscript qpdf psmisc
bash upload.sh
```

- 🗜️ PDFs over 25 pages are compressed in 25-page blocks and merged again.
- 📤 It pushes at 100 files, about 1 GB or 12 hours, whichever comes first.
- 🐘 Files over 100 MiB are not uploaded.

Settings are environment variables, for example:

```bash
DELETE_INVALID_PDFS=0 LOG_LEVEL_NUMBER=2 bash upload.sh
```

> ⚠️ **Warning:** by default, `upload.sh` permanently deletes PDFs that fail validation, including ones Git already tracks. `DELETE_INVALID_PDFS=0` skips damaged PDFs instead. A PDF that fails after repeated compression attempts may still be removed, so keep a backup.

💡 To run it while downloading, first add `*.part` to `.gitignore` so unfinished files aren't committed.

## 🩺 Troubleshooting

| Problem                   | Try this                                                                                         |
| ------------------------- | ------------------------------------------------------------------------------------------------ |
| 🚫 Repeated 403           | Open a PDF link in your browser. If it's refused too, wait a few hours or contact the site owner |
| 🔎 `no PDF links found`   | Check the `unexpected page` log line to see what the server sent                                 |
| 💽 Disk errors            | Free up space in the drive holding `PDFs/`                                                       |
| 🧩 Leftover `.part` files | Delete them while the downloader is stopped                                                      |

## 🌍 Why this data matters

These manuals record how an army kept real machines working, often far from a dealer or a factory. Their writers had to explain jobs clearly to people who might be seeing a machine for the first time. That makes many of them useful well beyond the military.

- 🔓 **Free to share.** The site describes them as free of copyright, so you can copy, print and pass them on.
- 📴 **Works offline.** Once downloaded, a manual needs no internet connection, account or subscription.
- 🧠 **Detailed.** Technical manuals often cover how a system works, how to maintain it and how to find faults.
- 🧰 **Practical.** Many are written around tasks, tools and parts instead of theory alone.
- 🕰️ **Historical.** They show how equipment was designed, supported and repaired at the time of writing.
- 🛟 **Preserved.** Each extra copy lowers the chance that a document disappears if one website goes offline.
- 💰 **Affordable.** A school or workshop with little money can build a technical library at the cost of storage and time.

## 🗂️ What is in the collection

The file name tells you what kind of document you are opening.

| Prefix | Type                    | What it usually holds                                        |
| ------ | ----------------------- | ------------------------------------------------------------ |
| `TM`   | Technical Manual        | Operation, maintenance, troubleshooting and parts lists      |
| `TB`   | Technical Bulletin      | Shorter notices: calibration, warranty, installation, safety |
| `LO`   | Lubrication Order       | Where, when and with what to lubricate a machine             |
| `MWO`  | Modification Work Order | Instructions for changing existing equipment                 |
| `SB`   | Supply Bulletin         | Supply and storage information and equipment handbooks       |

Endings are useful clues too. A `P` often marks a repair parts list, `CL` a checklist, and `HR` appears on some companion versions. Read the title page to be sure.

### 🧭 Subjects you will find

| Subject               | Examples from the list                                | Who might care                              |
| --------------------- | ----------------------------------------------------- | ------------------------------------------- |
| ⚡ Power              | Diesel, gasoline and tactical quiet generator sets    | Electricians, mechanics, emergency planners |
| 💧 Water              | Reverse osmosis purification units, centrifugal pumps | Water technicians, engineering students     |
| 🚜 Earthmoving        | Graders, loaders, scrapers, ditching machines, cranes | Operators, heavy equipment mechanics        |
| 🏗️ Materials handling | Forklifts and warehouse tractors                      | Warehouse teams, mechanics                  |
| 🔥 Firefighting       | Pumper fire trucks                                    | Fire history enthusiasts, pump technicians  |
| 🚁 Aviation           | Helicopter and aircraft operation and maintenance     | Aviation students, historians, museums      |
| 🚢 Marine and rail    | Landing craft, harbor tugs, locomotives               | Restorers, marine and rail historians       |
| 📻 Electronics        | Radios, installation kits, test equipment             | Radio hobbyists, electronics students       |
| 📏 Calibration        | Multimeters, oscilloscopes, torque cells              | Instrument technicians, labs                |
| 🧺 Field services     | Laundry units                                         | Logistics and relief planners               |
| 👕 Clothing           | Uniform and footwear fitting, textile repair shops    | Tailors, costume and history researchers    |
| 🔩 Shop practice      | Sheet metal, welding, machining, corrosion control    | Apprentices, trade teachers, hobbyists      |

## 🙋 How anyone can use this data

### 🎓 Students

- Pick a pump, engine or generator and draw its system diagram from the text.
- Compare a manual's troubleshooting chart with the method taught in class.
- Practice technical English. Manuals use short, repeated sentence patterns.
- Build a glossary of 50 tool and part names with your own definitions.
- Study how warnings, cautions and notes are ranked and placed.

### 👩‍🏫 Teachers and trainers

- Turn a maintenance schedule into a classroom planning exercise.
- Give teams a fault symptom and ask them to reason toward causes.
- Ask learners to rewrite one procedure in simpler or local language.
- Use exploded drawings to teach assembly order.
- Have the class list what has changed in safety practice since publication.

### 🔧 Mechanics and apprentices

- Learn general principles of engines, hydraulics, pneumatics and electrics.
- See how a structured inspection is organized, then adapt the idea to your shop.
- Support the repair or restoration of surplus equipment, after confirming the exact model and serial range.
- Improve your own job cards with clear tools, parts and check steps.

### 🌾 Farmers and rural workers

- Understand how diesel engines, pumps and generators are maintained.
- Create a lubrication and inspection calendar for your own machines, using **your maker's** fluids and intervals.
- Learn to record faults and repairs so patterns become visible.

### 💻 Programmers and data scientists

- 🔎 Build a full-text search engine over the collection.
- 🧾 Run OCR on scanned pages and measure its accuracy.
- 🏷️ Classify manuals by type using their file name prefixes.
- 🕸️ Link manuals that share a stock number or model name.
- ♿ Convert pages into screen-reader friendly text.
- 📱 Create an offline catalogue for low-cost phones.

Always link an answer back to the source page. Software that summarizes a manual can get numbers, units or steps wrong.

### 🌐 Translators

Translate general explanations into local languages so more people can learn a trade. Mark each work as an unofficial translation, keep the original number and date, and have someone who knows the equipment check it.

### 🏛️ Historians, writers and museums

- Trace how equipment changed from one model to the next.
- Research what daily work looked like for mechanics, launderers, tailors and operators.
- Write accurate exhibit labels for restored vehicles and machines.
- Help a family understand what a relative's military job involved.

### 🛠️ Hobbyists and restorers

- Identify parts on a surplus trailer, generator or compressor.
- Learn how a part was meant to come apart before touching it.
- Make scale models or 3D drawings from published illustrations.

## 🏘️ Improving your community

### 📚 A free offline library

1. Download the collection once on a reliable connection.
2. Put it on an external drive or a small local server.
3. Add a simple index by subject and title.
4. Offer it at a library, school or community centre.
5. Pick one volunteer to help visitors and keep a backup.

### 🤝 Repair workshops

Host a monthly session where people learn to inspect and maintain things. Use the manuals to explain principles, and the maker's instructions for the actual item being repaired. Keep repairs that need a licence, such as mains wiring, with qualified people.

### 👷 Skills training

A training group can build a short course from public material:

| Week | Theme              | Activity                                      |
| ---- | ------------------ | --------------------------------------------- |
| 1    | 🦺 Safety          | Identify hazards and protective equipment     |
| 2    | 🧰 Tools           | Name, choose and care for hand tools          |
| 3    | 🛢️ Lubrication     | Read a lubrication order and draft a calendar |
| 4    | ⚙️ Engines         | Trace fuel, air, oil and cooling paths        |
| 5    | ⚡ Electrics       | Read simple wiring diagrams                   |
| 6    | 💧 Pumps           | Discuss priming, seals and common faults      |
| 7    | 🔍 Troubleshooting | Work through fault cases on paper             |
| 8    | 📝 Documentation   | Write and test a one-page procedure           |

A course based on these manuals does not certify anyone. Pair it with a qualified instructor.

### 🚨 Emergency preparedness

Volunteers can use generator, pump, water and laundry manuals to understand what field services need: power, fuel, water, spare parts, trained people and space. This helps them ask better questions when planning. In a real emergency, follow local authorities and current official guidance.

### 🌱 Less waste

Learning to inspect, clean, lubricate and record faults can help equipment last longer. Longer-lasting equipment can mean lower costs and less scrap.

### 💼 Work and small business

- Use structured reading practice to prepare for a trade course.
- Borrow the layout of inspection tables for your own service records.
- Offer digitizing, indexing or translation help as a portfolio project.

## 💡 Starter projects

| Level     | Project                                              | Result                           |
| --------- | ---------------------------------------------------- | -------------------------------- |
| 🟢 Easy   | List 20 manuals on one subject                       | A reading list                   |
| 🟢 Easy   | Summarize one manual's table of contents             | A one-page guide                 |
| 🟡 Medium | Make a maintenance calendar template                 | A printable sheet                |
| 🟡 Medium | Build a title search page                            | A local catalogue                |
| 🔴 Hard   | OCR and index 100 manuals                            | Full-text search with page links |
| 🔴 Hard   | Translate a general-practice chapter with a reviewer | A local-language study aid       |

## 🧭 How to read a manual

1. 🆔 **Check the cover.** Note the number, date, model and serial range.
2. 🔄 **Check for changes.** A newer revision or change notice may exist.
3. ⚠️ **Read warnings first.** They often appear before the step they protect.
4. 📑 **Use the contents and index.** Few manuals need reading cover to cover.
5. 🧰 **Gather the list.** Note tools, materials and people required.
6. ✍️ **Take notes.** Record the page number for anything you reuse.

## ⚠️ Use it safely and responsibly

- 🕰️ **Manuals may be outdated.** Methods, chemicals and standards change. Old procedures may involve asbestos, hazardous solvents or other materials that need special handling.
- 🎯 **Model matters.** Torque values, fluids and clearances for one machine can damage another.
- 🪂 **Never rely on these for aircraft, parachutes or other life-support equipment.** Those need current approved documents and certified people.
- 🏗️ **Lifting and earthmoving** require training and, in many places, a licence.
- ⚡ **Generators** can kill through carbon monoxide or feeding power back into the grid. Run them outdoors, away from openings, and have an electrician make any building connection.
- 💧 **Drinking water** must be tested. Reading a purification manual does not make water safe.
- ⚖️ **Check each document.** Look for distribution or export notices and follow the law where you live, especially before redistributing.
- 🏷️ **Do not imply endorsement.** This project is not affiliated with the US government or the website.

## ❓ Frequently asked questions

**Do I need to download everything?**
No. You can open single manuals on the website. A full copy is mainly useful for offline libraries and research. The program as written downloads the whole list.

**How much disk space do I need?**
The total has not been measured. Watch the size of `PDFs/` as it grows and use a drive with plenty of free space.

**Can I stop and continue tomorrow?**
Yes. Press Ctrl+C and run the program again from the same folder.

**Why is it so slow?**
The site limits downloads to 50 per hour, and the program respects that.

**Will the files be searchable?**
Some PDFs may be scanned images. Those need OCR before text search works.

**Can I print and hand out a manual?**
The site says the manuals can be freely copied. Check the document's own notices first, and label old material as old.

**Can this replace professional training?**
No. It supports learning. It does not replace instruction, certification or supervision.

## 📖 Glossary

| Term                       | Meaning                                                |
| -------------------------- | ------------------------------------------------------ |
| **Calibration**            | Comparing an instrument with a known reference         |
| **Hydraulics**             | Moving force through liquid under pressure             |
| **Pneumatics**             | Moving force through compressed gas                    |
| **NSN**                    | National Stock Number, an identifier for a supply item |
| **OCR**                    | Turning pictures of text into searchable text          |
| **Preventive maintenance** | Checks and service done before something fails         |
| **Troubleshooting**        | Finding the cause of a fault step by step              |
| **Exploded view**          | A drawing that shows parts separated in assembly order |

## 🤲 Contributing

- 🐛 Open an issue if the downloader fails, and include the log lines.
- 📝 Suggest subject indexes, reading lists or corrections.
- 🔐 Remove private paths or other personal details from logs before posting them.
- 🧪 Test changes without sending heavy traffic to the website.

## 📄 License

The code is released under the [MIT License](LICENSE). 🎉
