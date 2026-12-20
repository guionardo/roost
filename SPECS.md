# Especificação do Projeto — Monitoramento e Acesso Remoto em Go

## 1. Objetivo e Premissas
Construir um sistema próprio de monitoramento e acesso remoto para máquinas da rede local (e potencialmente remotas), composto por:
- **Agente leve (`agent`)** em **Go** para **Linux**, **Windows** e **macOS** (com suporte a **Android** como fase opcional).
- **Servidor central + Dashboard (`server`)** em **Go**, compilado em **binário único**, com **armazenamento de controle local (JSON atômico)** e **interface web embutida (`go:embed`)**, sem dependência obrigatória de Node.js em produção.

> Decisões de arquitetura vigentes: [`docs/adr/`](./docs/adr/). Onde divergirem deste documento, as ADRs prevalecem (ex.: ADR-0003 substitui SQLite; ADR-0013 define o dashboard em HTML/JS; ADR-0014 define a atualização do agente; ADR-0015 define os usuários de serviço não-root).

> **Status (2026-12-20):** v1 e v2.0 (autenticação local/OIDC, papéis, manutenção) implementados e em teste na NanoPi (servidor `v0.0.28-test`, Prometheus/Grafana conectados); detecção de ociosidade, helper Windows, diagnóstico local do agente e terminal ConPTY verificados em `mauricio`. Ver [`ROADMAP.md`](./ROADMAP.md).

### Premissas de operação
- Rodar com **baixo consumo de memória e CPU**, inclusive em hardware modesto ou nós compartilhados com outros serviços.
- Diferenciar **máquina online/conectada** (agente com conexão ativa/heartbeat recente) de **usuário ativo** (inatividade de teclado/mouse < 5 min na sessão de console; estados `active`/`inactive`/`unknown`) — detecção de ociosidade e aplicativo em primeiro plano best-effort implementadas (ADR-0010).
- Priorizar simplicidade de deploy, reconexão automática e observabilidade clara.

---

## 2. Escopo do MVP (v1)
### Incluído no v1
- Autenticação local simples (usuário/senha ou token de sessão; modo padrão de admin único, ADR-0005) e listagem de máquinas registradas.
- Status de conexão (`online`/`offline`), *last seen* e métrica de ociosidade do usuário (`active`/`inactive`/`unknown`; limiar de 5 min) — best-effort, histórico durável no Grafana (ADR-0010).
- Coleta de carga de **CPU**, **memória**, **uptime** do host e do agente, e de **todos os sistemas de arquivos montados** (usado, livre e total por ponto de montagem).
- Listagem de **processos em execução** (sob demanda ou em intervalo maior para economizar recursos), com busca por nome/usuário/PID e paginação.
- Identificação do **processo/aplicativo em primeiro plano** (quando disponível na sessão/ambiente) — best-effort implementada sem títulos de janela (ADR-0010).
- **Terminal remoto** integrado ao dashboard via canal do agente (PTY no Linux/macOS; **ConPTY no Windows 10 1809+**, ADR-0007), além da opção de conviver com **SSH direto** quando aplicável. As sessões executam como o usuário do agente (não root; ADR-0015) e cada máquina precisa ter o terminal **habilitado explicitamente** (padrão: desabilitado).
- **Instalação e atualização do agente servidas pelo servidor** (`/download/...`, manifesto assinado com SHA-256; auto-update no Unix e no Windows após a primeira instalação com o instalador atual, ADR-0014/ADR-0016).
- **Versões** do servidor e do agente visíveis no dashboard.

### v2.0 — Autenticação para exposição pública (implementado)

- Modos explícitos `local` (admin único, retrocompatível) ou `oidc` (Keycloak/OpenID Connect); sem login misto (ADR-0005).
- Papéis fixos `admin`, `operator` e `viewer`: `admin`/`operator` controlam máquinas e terminal; `viewer` é somente leitura; sem ACL por máquina.
- Login OIDC via Authorization Code + PKCE com state/nonce, mapeamento de papéis a partir do ID token e negação (403, sem cookie de sessão) de usuários sem papel mapeado.
- Modo manutenção global persistido no control store, exclusivo de `admin`: não-admins recebem 503 e WebSockets abertos (live e terminal) são encerrados; sessões WebSocket também expiram com o JWT.
- Hardening: cookies `HttpOnly`/`SameSite=Lax`/`Secure` atrás de HTTPS ou proxy confiável (`-trust-proxy`), validação de `Origin`, CSP/cabeçalhos de segurança, throttle de login/OIDC e tokens de agente por máquina.

### Fora do v1 (evitar complexidade e bloat)
- Suporte a Intel AMT / MPS, broker MQTT interno, modo *multiserver* ou sistema de plugins.
- Gravação contínua de sessões de tela/vídeo no servidor.
- Compilação dinâmica de agentes dentro do binário do servidor.
- Gerenciamento complexo de certificados ACME/Let's Encrypt dentro do binário (preferir TLS direto/certificado local ou *reverse proxy* quando necessário).

---

## 3. Arquitetura Geral

```text
+-----------------------+
|   Browser (Dashboard)   |
+-----------+-----------+
            | HTTPS / WSS
            v
+-----------+-----------+       TLS / WebSocket (outbound do agente)       +-------------------+
|      Server (Go)      |<------------------------------------------------>|     Agent (Go)    |
|  - Auth & Sessões     |   - Registro & Heartbeat (JSON/binário)          |  - Collectors OS  |
|  - Hub em memória     |   - Métricas & Processos                         |  - Idle & Foregr. |
|  - Relay de Terminal  |   - Sessão PTY/ConPTY (stdin/out/err/resize)     |  - PTY / ConPTY   |
|  - UI (go:embed)      |                                                  +-------------------+
|  - Controle JSON      |
+-----------------------+
```

> No v1: ociosidade do usuário e aplicativo em primeiro plano best-effort (`active`/`inactive`/`unknown`, limiar de 5 min; ADR-0010; apenas nome do processo/aplicativo, sem títulos de janela; Wayland/headless podem ficar vazios); terminal usa PTY no Linux/macOS e ConPTY no Windows 10 1809+ (ADR-0007); atualização do agente via manifesto assinado do servidor (ADR-0014/ADR-0016); terminal exige habilitação por máquina.
