# CDT Guard

[![CI](https://github.com/YCJE/CDTGuard/actions/workflows/ci.yml/badge.svg)](https://github.com/YCJE/CDTGuard/actions/workflows/ci.yml)
[![Release](https://github.com/YCJE/CDTGuard/actions/workflows/release.yml/badge.svg)](https://github.com/YCJE/CDTGuard/actions/workflows/release.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

阿里云 **CDT 流量守卫**与 **ECS 自动化管理面板**。用一个静态 Go 二进制 + 内嵌前端 + SQLite，完成流量监控、阈值熔断停机、定时开关机、抢占式保活、批量管理、费用账单与公开只读状态页。

> 本项目基于 [wang4386/CDT-Monitor](https://github.com/wang4386/CDT-Monitor)（MIT）派生并重构核心模型，详见 [NOTICE](NOTICE)。CDT Guard 不是阿里云官方产品。

## 目录

- [核心特性](#核心特性)
- [重要前提：CDT 流量是账号共享池](#重要前提cdt-流量是账号共享池)
- [快速安装](#快速安装)
- [反向代理与 HTTPS](#反向代理与-https)
- [首次初始化](#首次初始化)
- [RAM 权限](#ram-权限)
- [忘记密码与初始化令牌](#忘记密码与初始化令牌)
- [单机模式与多机模式](#单机模式与多机模式)
- [公开页面与字段边界](#公开页面与字段边界)
- [流量保护与自动化规则](#流量保护与自动化规则)
- [费用与账单](#费用与账单)
- [通知](#通知)
- [配置与数据目录](#配置与数据目录)
- [升级、卸载与备份](#升级卸载与备份)
- [本地开发与测试](#本地开发与测试)
- [发布流程](#发布流程)
- [API 概览](#api-概览)
- [项目结构](#项目结构)
- [已知边界与路线图](#已知边界与路线图)
- [免责声明](#免责声明)

## 核心特性

- **单机 / 多机双模式**：单机模式是 1 个云账号 + 1 个流量池 + 1 个主实例的详情式首页；多机模式按流量池分组，支持批量刷新、启停与批量设置。
- **三层模型**：`云账号 → 流量池（中国内地 / 非中国内地）→ ECS 实例`。同一阿里云账号可分别管理两个 CDT 流量池。
- **流量保护**：预警线、停机线、熔断锁存、本月临时放行、重新布防、次月自动恢复开关（默认关闭）。
- **自动化优先级**：熔断保护 > 定时 / 保活。熔断锁存、人工停机（`manual_hold`）、数据过期都会阻止自动开机。
- **定时与保活**：每日时间或五段式 Cron；抢占式保活支持指数退避与失败通知；服务重启后 10 分钟补偿窗口内最多补执行一次。
- **CDT 资格校验**：通过 ECS 计费方式与网络类型校验实例是否适用 CDT；固定带宽、经典网络等不适用实例会明确提示。
- **费用与账单**：通过阿里云 BSS 读取账户余额、实例当月账单与 CDT 产品账单汇总，6 小时缓存、CNY/USD 分开显示。
- **公开只读状态页**：默认关闭；开启后仅展示公开别名、运行状态、流量池用量/额度/百分比/更新时间及可选趋势图，IP 与敏感信息永不进入公开接口。
- **IP 按需查看**：公网 IPv4/IPv6 只通过管理员独立接口读取，不入概览接口，并写入审计日志。
- **通知**：SMTP / Telegram Bot / 通用 Webhook（支持 HMAC-SHA256 签名），事件异步 Outbox 重试。
- **安全**：一次性初始化令牌、Argon2id 管理员密码、会话 Cookie + CSRF、可信代理配置、AK 与通知密钥 AES-GCM 加密、审计日志、严格 CSP。
- **轻量部署**：二进制本身无 Docker / Nginx / Node / Redis / MySQL 运行时依赖；本地模式默认只监听 `127.0.0.1:43210` 或按需开放，域名模式可自动安装 Nginx/Certbot 提供 HTTPS。
- **流畅体验**：GET 不触发云 API；条件请求 ETag / 304；响应 gzip；首屏 JS 约 62 KB gzip、CSS 约 12 KB gzip；设置、账单、事件、实例详情按路由懒加载；暗/亮主题与移动端适配。

## 重要前提：CDT 流量是账号共享池

阿里云 CDT 公网流量按**阿里云账号**统计，并由同账号下的 ECS、EIP、CLB 等产品共同消耗。当前官方免费额度参考为：

- 中国内地流量池：20 GB / 月
- 非中国内地流量池：200 GB / 月

额度可编辑，**最终以阿里云控制台与账单为准**。因此：

- 单机模式下的“流量”是该账号对应区域池的共享用量，不是单台 ECS 独享流量。
- 若同账号、同池还有其他流量来源，面板会在单机首页标明“账号共享池”，建议改用多机模式。
- CDT 账单最长 6 小时出账，流量接口也可能存在小时级延迟。本面板的阈值关机是**止损保护**，不是实时硬封顶；建议停机线保留至少 10% 余量，并在 ECS 侧配合带宽限制。

## 快速安装

支持 Linux + systemd、`amd64` / `arm64`。发布页：[Releases](https://github.com/YCJE/CDTGuard/releases)。

### 交互式安装（推荐）

```bash
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash
```

安装时会依次询问（直接回车使用默认值）：

1. **面板模式**：单机（1 个 ECS）或多机（多个流量池/实例）；
2. **访问方式**：
   - **域名 + 自动 HTTPS**：输入域名和可选的 Let's Encrypt 通知邮箱，脚本会自动安装 Nginx 与 Certbot（支持 apt/dnf/yum/apk/zypper），配置 Nginx 反向代理、通过 webroot 申请并自动续期证书，并将面板后端限制为 `127.0.0.1` 只允许本机 Nginx 访问；
   - **本地 / 服务器 IP 直接访问**：无需域名，默认监听 `0.0.0.0:43210`（可改为 `127.0.0.1:43210` 仅通过 SSH 隧道访问），使用 HTTP 明文访问；
   - 若系统启用了 ufw/firewalld，脚本会自动放行所需端口（域名模式为 80/443；本地非回环监听为面板端口）。

### 非交互式安装 / 自动化示例

```bash
# 域名 + 自动 Nginx + Let's Encrypt
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- \
  --non-interactive --mode single --access domain --domain panel.example.com --email you@example.com

# 本地 SSH 隧道访问（默认 127.0.0.1:43210）
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- \
  --non-interactive --mode single --access local --listen 127.0.0.1:43210

# 直接 IP 访问（HTTP）
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- \
  --non-interactive --mode multi --listen 0.0.0.0:43210
```

安装脚本会：

1. 识别架构并下载最新 Release 安装包与 `checksums.txt`，校验 SHA-256 后才解包。
2. 创建系统用户/组 `cdt-guard`、目录以及加固后的 systemd 服务：
   - 二进制：`/opt/cdt-guard/bin/cdt-guard`
   - 管理菜单：`/opt/cdt-guard/bin/cdt-guard-menu`
   - 安装脚本副本：`/opt/cdt-guard/install.sh`
   - 数据：`/var/lib/cdt-guard/`（`data.sqlite`、`master.key`、`setup.token`）
   - 配置：`/etc/cdt-guard/config.toml`
   - 服务：`/etc/systemd/system/cdt-guard.service`
3. 安装包装命令：
   - `sudo cdt-guard`：打开交互式管理菜单；`cdt-guard status|reconfigure|upgrade|uninstall` 也可直接使用
   - `sudo cdt-guard-passwd`：本机重置管理员密码
   - `sudo cdt-guard-setup-token --rotate`：重新生成一次性初始化令牌（仅未初始化时有效）
4. 启动服务并执行健康检查；域名模式会自动安装并配置 Nginx + Certbot、申请证书并安装续期重载钩子。
5. 打印一次性初始化令牌、访问地址与常用管理命令。

> 域名模式配置失败（例如 DNS 未解析、80 端口不可达导致证书申请失败）时，面板会保持在本机 `127.0.0.1` 上运行并给出错误提示；修复 DNS/防火墙后执行 `sudo cdt-guard reconfigure` 即可重试，无需重装。

### 安装选项

```bash
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --help
```

常用参数：

| 参数 | 说明 |
| --- | --- |
| `--mode single\|multi` | 首次初始化时的默认模式，之后可在设置中切换 |
| `--access local\|domain` | 访问方式：本地/直接 IP（HTTP）或域名自动 HTTPS（Nginx + Let's Encrypt） |
| `--domain DOMAIN` | 绑定域名（隐含 `--access domain`，会自动转为小写并校验格式） |
| `--email EMAIL` | Let's Encrypt 通知邮箱（可留空） |
| `--listen ADDR` | 监听地址。本地模式默认 `127.0.0.1:43210`（交互式默认 `0.0.0.0:43210`）；域名模式后端强制为 `127.0.0.1:<端口>` |
| `--trusted-proxy CIDR` | 信任来自该代理 CIDR 的 `X-Forwarded-For` / `X-Forwarded-Proto`，可重复指定；域名模式会自动加入 `127.0.0.1/32` 与 `::1/128` |
| `--non-interactive` | 不询问交互问题（无 TTY 时也会自动非交互），使用默认值/参数 |
| `--version X.Y.Z` | 安装/升级到指定版本，默认 `latest` |
| `--from-file PATH\|URL` | 从本地或远端安装包安装（需校验 `--sha256` 或同目录 `checksums.txt`） |
| `--sha256 HEX` | `--from-file` 的预期 SHA-256 |
| `--reconfigure-access` | 仅修改访问方式（域名 HTTPS / 本地 IP），不重新下载或替换程序 |
| `--uninstall` | 停止并移除服务、程序、包装命令与 Nginx 站点，保留数据、配置与证书 |
| `--purge` | 与 `--uninstall` 一起使用：同时删除数据、配置、备份、证书、系统用户与组 |

可用环境变量：`CDT_GUARD_REPO`（默认 `YCJE/CDTGuard`）、`CDT_GUARD_VERSION`、`CDT_GUARD_DOWNLOAD_BASE`、`CDT_GUARD_DOMAIN`、`CDT_GUARD_EMAIL`、`CDT_GUARD_ALLOW_UNVERIFIED`（仅本地 `--from-file` 调试用，不推荐）。

## 安装后管理（cdt-guard 菜单）

安装完成后在任意终端输入：

```bash
sudo cdt-guard
```

即可打开类似 x-ui 的管理菜单，支持：

1. 查看状态、访问地址、版本与一次性初始化令牌
2. 启动 / 停止 / 重启面板服务
3. 查看最近日志
4. 修改访问方式（域名 HTTPS / 本地 IP，自动重配 Nginx/证书）
5. 升级面板（可选指定版本，自动备份并回滚失败）
6. 重置管理员密码、重新生成初始化令牌
7. 卸载面板（可选择保留数据或彻底删除数据/配置/备份/证书）

也可以直接使用子命令：

```bash
sudo cdt-guard status          # 查看状态与访问地址
sudo cdt-guard reconfigure     # 修改域名 HTTPS / 本地访问
sudo cdt-guard upgrade         # 升级到最新版；也可 cdt-guard upgrade 1.2.3
sudo cdt-guard uninstall       # 卸载（保留数据与配置）
sudo cdt-guard uninstall --purge  # 彻底卸载（含数据、配置、备份、证书）
```

`cdt-guard serve`、`cdt-guard admin reset-password`、`cdt-guard setup-token`、`cdt-guard migrate` 等底层命令仍可通过包装命令调用（`admin`/`setup-token`/`migrate`/`serve` 会自动以 `cdt-guard` 服务用户身份运行以保持密钥与数据库文件属主正确）。修改访问方式失败时会自动回滚到修改前的 `config.toml`、域名标记、Nginx 配置与监听地址（升级附带重配失败时也会回滚二进制）；若自定义了 `data_dir`，安装/升级会自动将其加入 systemd `ReadWritePaths`、修复属主并纳入升级前备份，但请勿把 `data_dir` 放在 `/home`、`/root`、`/etc`、`/usr`、`/opt/cdt-guard` 等系统目录下。

## 反向代理与 HTTPS

### 自动配置（推荐）

安装或 `sudo cdt-guard reconfigure` 选择“域名 + 自动 HTTPS”即可自动完成 Nginx、Certbot、续期重载钩子、可信代理与防火墙配置。

### 临时通过 SSH 隧道访问（无需配置域名）

```bash
ssh -N -L 43210:127.0.0.1:43210 <user>@<server>
```

然后在浏览器打开 `http://127.0.0.1:43210`。

### 手动配置 Caddy / Nginx

仓库提供 [packaging/nginx.conf.example](packaging/nginx.conf.example) 与 [packaging/Caddyfile.example](packaging/Caddyfile.example)。手动配置 Nginx 时需要正确传递 `Host`、`X-Forwarded-For`、`X-Forwarded-Proto`，并在 `/etc/cdt-guard/config.toml` 中把实际代理来源地址加入 `trusted_proxies`，然后重启服务：

```toml
trusted_proxies = ["127.0.0.1/32", "::1/128"]
```

面板只对来自 `trusted_proxies` 的连接采信转发头，避免通过伪造 `X-Forwarded-For` 绕过登录限速。默认不信任任何代理头。

## 首次初始化

1. 按上方方式访问面板。首次访问进入初始化向导。
2. 输入安装脚本输出的一次性 setup token（也保存在 `/var/lib/cdt-guard/setup.token`，权限 `0600`，属主 `cdt-guard`）。
3. 设置管理员密码（10～256 个字符）并选择单机/多机模式（会预选 `--mode` 指定的模式）。
4. 登录后点击“添加云账号”：
   - 填写账号显示名、站点（中国站/国际站）、AccessKey ID / Secret、地域；
   - 点击“发现该地域的 ECS”，选择适用 CDT 的实例（不适用实例会在列表中标明原因）；
   - 单机模式只允许选择 1 个实例，并需确认“账号共享池”说明；
   - 设置流量池额度、预警线、停机线、保护模式、次月自动恢复开关；
   - 选择默认停机模式：节省停机（`StopCharging`）或普通停机（`KeepCharging`）。
5. 完成后后台会异步拉取流量与实例状态；页面轮询状态时使用 ETag，不会等待阿里云接口。

## RAM 权限

强烈建议使用专用 RAM 用户与自定义最小权限策略，不要使用主账号 AccessKey，也不要直接授予 `AliyunECSFullAccess` 等宽权限。

本面板实际调用的操作：

| 用途 | 操作 |
| --- | --- |
| 查询 CDT 流量 | `cdt:ListCdtInternetTraffic` |
| 发现实例、读取状态与公网 IP | `ecs:DescribeInstances` |
| 手动/自动/熔断/批量开关机 | `ecs:StartInstance`、`ecs:StopInstance` |
| 账户余额（可选） | `bss:QueryAccountBalance` |
| 实例当月账单（可选） | `bss:DescribeInstanceBill` |
| CDT 产品账单汇总（可选） | `bss:QueryAccountBill` |

示例策略骨架（请按自己的账号与地域收敛资源范围，并在 RAM 策略编辑器中确认操作名称）：

```json
{
  "Version": "1",
  "Statement": [
    {
      "Effect": "Allow",
      "Action": [
        "cdt:ListCdtInternetTraffic",
        "ecs:DescribeInstances",
        "ecs:StartInstance",
        "ecs:StopInstance",
        "bss:QueryAccountBalance",
        "bss:DescribeInstanceBill",
        "bss:QueryAccountBill"
      ],
      "Resource": "*"
    }
  ]
}
```

说明：

- 不授予 BSS 权限时，流量保护、开关机、公开页等功能仍然正常，费用页会显示对应权限错误。
- ECS 启停权限在支持资源级授权的场景下，可进一步限定到被管理实例的 ARN。
- 只有 **VPC 网络、按流量计费且已升级 CDT 计费** 的 ECS 才适用流量保护；固定带宽或经典网络实例会被标记为不适用。
- 面板建议部署在**独立于受管 ECS 的常开 VPS**。若面板与被管 ECS 在同一台机器，自动关机后面板会一并离线，无法自动恢复或继续保护。

## 忘记密码与初始化令牌

本面板不提供未登录的网页找回密码入口。

登录 VPS 后执行：

```bash
sudo cdt-guard-passwd
```

- 交互式隐藏输入新密码并二次确认；也支持 `--stdin` 供自动化输入。
- 包装命令以 `cdt-guard` 服务用户身份执行，避免 root 写入 SQLite/WAL 导致权限问题。
- 重置成功后所有登录会话立即失效，并记录审计日志 `password_reset_cli`（操作人 `cli`）。

等价的显式命令：

```bash
sudo -u cdt-guard /opt/cdt-guard/bin/cdt-guard admin reset-password --config /etc/cdt-guard/config.toml
```

初始化令牌遗失（仅尚未初始化时有效）：

```bash
sudo cdt-guard-setup-token --rotate
```

## 单机模式与多机模式

| 维度 | 单机模式 | 多机模式 |
| --- | --- | --- |
| 约束 | 恰好 1 个云账号、1 个流量池、1 个实例 | 多个账号、多个流量池、多个实例 |
| 首页 | 单实例详情式仪表盘 | 统计卡 + 流量池分组 + 实例表 |
| 流量 | 显示“账号共享池”用量 | 池用量显示在分组头部，不拆成实例独享 |
| 实例操作 | 开机、关机、刷新、暂停保护、查看 IP | 单条操作 + 勾选后批量刷新/启停/批量设置 |
| 自动化 | 实例设置中配置计划、保活、熔断参与状态 | 同左，可批量修改常用项 |
| 公开页 | 单个实例 + 流量池大卡 | 多个流量池卡片，可切换趋势 |

规则：

- 单机 → 多机随时允许，不改动任何数据。
- 多机 → 单机要求当前恰好 1 个活跃流量池和 1 个活跃实例，否则返回冲突并提示先移除多余配置。
- 单机模式下添加第二个账号/流量池/实例会被拒绝；若删除了唯一实例，可在该可见流量池中重新添加 1 个实例。
- 同一账号在**多机模式**下可再添加另一个区域的流量池（中国内地 / 非中国内地各一个），然后向该池添加实例。
- 删除账号会同时从面板移除其所有流量池与实例（含计划、保活、熔断监控）；删除账号下最后一个流量池会被拒绝，应改用“删除账号”。

## 公开页面与字段边界

公开页面默认**关闭**。可在“设置 → 公开页面”开启，并可单独开启“公开趋势图”（默认关闭）。

公开接口 `/api/public/v1/overview` 严格只返回：

| 层级 | 字段 |
| --- | --- |
| 顶层 | `enabled`、`updated_at`、`pools[]` |
| 流量池 | `id`（随机不透明 ID）、`used_gb`、`quota_gb`、`percentage`、`updated_at`、`instances[]` |
| 实例 | `id`（随机不透明 ID）、`name`（公开别名）、`status` |

永不进入公开接口/页面的信息：

- 公网/私网 IPv4、IPv6；
- 实例 ID、地域、云账号、AccessKey 信息；
- 预警线、停机线、保护模式、定时/保活配置、停机原因；
- 事件日志、错误详情、余额、费用与账单；
- 任何管理接口或写入操作。

其他规则：

- 公开页与访客接口由服务端独立投影生成，不是把管理端 DTO 删除字段后返回。
- 访客不能调用刷新或任何控制操作；访客无法通过公开接口消耗云 API。
- 公网 IP 只能由管理员在实例详情/单机首页点击“查看 IP”时通过独立接口读取，响应 `Cache-Control: no-store`，并写审计日志。
- 公开响应使用 `Cache-Control: public, max-age=15, stale-while-revalidate=30` + ETag；管理接口使用 `private, no-cache` + ETag。
- 建议将公开别名设置为不含敏感主机名、IP 或内部编号的展示名。

## 流量保护与自动化规则

### 默认参数

| 参数 | 默认值 |
| --- | --- |
| 流量轮询间隔 | 300 秒（可配置 60～1800 秒） |
| 额度模板 | 中国内地 20 GB，非中国内地 200 GB（可编辑） |
| 预警线 / 停机线 | 80% / 90%（按 GB 存储，界面同时显示百分比） |
| 保护模式 | 达到停机线自动关机 / 仅通知 / 关闭 |
| 停机模式 | 初始化时显式选择，单机推荐 `StopCharging` |
| 次月自动恢复 | 默认关闭 |
| 数据过期判定 | `max(15 分钟, 3 × 轮询间隔)` 未成功抓取 |
| 通知 | 事件通知，默认不启用任何渠道 |

### 优先级与锁存

1. **阈值熔断优先级最高**。
2. 流量达到停机线且保护模式为自动关机时：创建当前账期熔断锁存，记录 `guard_triggered` 事件并通知，对池内 `guard_auto_stop=true` 且未停止的实例入队关机。
3. 同一流量池同一账期只触发一次熔断；关机失败保持锁存、写严重事件并通知，后续监控周期会继续重试尚未停止的实例。
4. 熔断锁存期间：
   - 手动开机返回 `guard_latched`；
   - 定时开机、保活启动、次月恢复之外的自动开机全部跳过；
   - 定时关机仍允许执行。
5. 解除熔断：
   - 如果当前用量仍 ≥ 停机线，必须选择“本月临时放行”（`overridden`），本账期不再自动熔断，但不会自动开机；
   - 如果已低于停机线（例如已提高额度/停机线），可仅解除锁存；
   - “重新布防”会取消本月放行，并在下次评估时按阈值重新判定。
6. 次月自动恢复：
   - 进入新账期后自动关闭上一账期的锁存；
   - 仅当流量池开启“次月自动恢复”时，才对该池中 `guard_stopped_month = 上月`、未人工停机、且当前未运行的实例发送开机指令；
   - 人工停机的实例不会被恢复。
7. 数据过期/未知：
   - 仍展示最后一次成功数据并标记“数据过期”；
   - 自动开机、保活、次月自动恢复不会执行；
   - 告警通知只发一次，数据恢复后发送 `data_recovered`。

### 手动操作

- **关机**：调用 `StopInstance`，设置 `manual_hold=true`；自动计划与保活不会拉起该实例，直到手动开机。已停止实例再次手动关机会直接进入人工停机状态。
- **开机**：清理 `manual_hold` 与 `guard_stopped_month`（手动开机后次月自动恢复不再针对该实例）。熔断锁存期间需先解除熔断或选择本月放行；数据过期时需二次确认。
- 同一实例已有排队/执行中的动作或批量启停任务包含该实例时，新的单实例动作返回 `instance_action_pending`（409），避免开/关机指令乱序；批量任务遇到有单实例动作正在进行的实例会跳过并说明原因。
- **暂停保护**：暂停该流量池后续阈值评估；已有熔断锁存仍然生效。
- **批量操作**：
  - 刷新：按涉及的流量池逐池刷新，返回逐项结果；
  - 关机：需要二次确认，对每个实例设置人工停机，逐项返回成功/跳过/失败；
  - 开机：不提供强制越过熔断，被锁存/数据过期的实例跳过并说明原因；
  - 批量设置：可批量修改停机模式、是否参与熔断自动关机、保活开关、定时计划。

### 定时与保活

- 定时计划支持：
  - 简单模式：每日开机/关机时间（关机早于开机表示跨午夜窗口）；
  - 进阶模式：五段式 Cron（分 时 日 月 周），可在实例设置中预览接下来 5 次执行时间。
- 时区由“设置 → 常规 → 业务时区”控制，默认 `Asia/Shanghai`；CDT 账期始终按北京时间自然月。
- 定时开机在熔断锁存、人工停机或数据过期时跳过并记事件；定时关机始终执行；同一计划周期通过事件键幂等。
- 保活仅在启用、实例为 `Stopped`、未熔断、未人工停机、数据未过期、处于允许运行窗口内且到达退避时间时尝试开机。
  - 存在计划时，允许运行窗口为计划的开机→关机区间；无计划时全天开放；
  - 失败按 1/2/4/8/15 分钟退避，连续失败计入状态并在第 3 次及之后按策略通知；
  - 开机指令成功后重置失败计数。

## 费用与账单

- 数据来源：阿里云 BSS OpenAPI。
  - 账户余额：`QueryAccountBalance`；
  - 实例当月账单：`DescribeInstanceBill`（每账号分页拉取一次，本地按实例聚合）；
  - CDT 产品当月账单：`QueryAccountBill`（按产品分组，匹配包含 `cdt` 的产品 Code 或“云数据传输 / Cloud Data Transfer”的产品名后汇总）。
- 缓存 6 小时，可在账单页或单机首页手动刷新；手动刷新有 10 分钟冷却。
- 当月账单标注“仅供参考”，最终以阿里云费用中心为准。
- 不同币种（CNY / USD）分开展示，不混加。
- 某个账单接口失败不会阻塞其他数据，失败原因显示在对应卡片中。
- 不在本地推算 CDT 阶梯价格或优惠券，不伪造估算金额。

## 通知

在“设置 → 通知”配置，保存后可按渠道发送测试通知：

| 渠道 | 说明 |
| --- | --- |
| 邮件 SMTP | 支持 SSL/TLS（常用 465）、STARTTLS（常用 587）或可选不加密（`none`，无密码中继）；填写服务器、端口、用户名、密码/授权码、收件人 |
| Telegram Bot | 填写 Bot Token、Chat ID；可自定义 API 地址与 `http://` / `socks5://` 代理 |
| 通用 Webhook | JSON POST；可配置 HMAC-SHA256 签名密钥 |

Webhook 请求：

- `Content-Type: application/json`
- 配置密钥后附加 `X-CDT-Signature: sha256=<hex>`，签名内容为原始请求体（`HMAC-SHA256(secret, rawBody)`）
- 请求体字段：`id`、`type`、`title`、`summary`、`fields`、`created_at`

主要事件类型：`guard_warning`、`guard_triggered`、`guard_stop_sent`、`guard_stop_failed`、`guard_reset`、`guard_rearmed`、`guard_resolved`、`guard_paused`、`guard_resumed`、`month_rollover`、`auto_recovered`、`keepalive_start`、`keepalive_failed`、`schedule_start`、`schedule_stop`、`schedule_skipped`、`auto_action_failed`、`data_stale`、`data_recovered` 等。

- 通知通过 Outbox 异步发送并按退避重试；云 API 与控制操作不等待通知完成。
- 通知密钥不回显；编辑时留空表示保持原值。

## 配置与数据目录

### `/etc/cdt-guard/config.toml`

```toml
# 监听地址；默认仅回环，由反向代理提供 HTTPS
listen = "127.0.0.1:43210"

# 数据目录（SQLite、master.key、setup.token、升级备份由脚本另行保存）
data_dir = "/var/lib/cdt-guard"

# 首次初始化向导预选的模式：single 或 multi
initial_mode = "single"

# 只信任这些代理来源的 X-Forwarded-* 头；留空表示不信任任何代理头
trusted_proxies = []
```

- 修改配置后执行 `sudo systemctl restart cdt-guard`。
- 业务设置（阈值、通知、公开页、管理员密码等）保存在加密数据库中，通过 Web 设置页维护。
- 服务级环境变量：`CDT_GUARD_CONFIG`、`CDT_GUARD_LISTEN`、`CDT_GUARD_DATA_DIR`、`CDT_GUARD_WORKERS`（后台 Worker 数，默认 4）。
- CLI 参数优先级：命令行 flag > 环境变量 > 配置文件 > 默认值。

### 数据目录 `/var/lib/cdt-guard/`

| 文件 | 说明 |
| --- | --- |
| `data.sqlite`（含 WAL/SHM） | 账号、流量池、实例、历史采样、事件、审计、任务、账单缓存、会话 |
| `master.key` | 32 字节主密钥，用于解密 AccessKey Secret 与通知凭据（`0600`） |
| `setup.token` | 未初始化时的一次性令牌，初始化成功后自动删除 |

**备份时必须同时保存 `data.sqlite*` 与 `master.key`**。丢失 `master.key` 后，数据库中的已加密 Secret 无法恢复；如果检测到 `data.sqlite` 已存在但 `master.key` 缺失，服务会拒绝启动并提示从备份恢复，而不是静默生成新密钥。建议定期备份整个 `/var/lib/cdt-guard` 目录并限制访问权限。

### 数据与历史保留

- 原始流量采样：最近 14 天（按轮询写入，自动清理更早数据）；
- 小时聚合：保留约 13 个月，支持“本月”趋势；
- 日聚合：保留约 24 个月；
- 历史接口支持 `24h` 与 `month` 范围，返回前降采样到最多约 360 个点；
- 历史月份数据即使小时聚合缺失，也会回退展示当前运行态最新采样；
- 已完成/失败的 Job 与通知 Outbox：保留 14 天；
- 幂等动作记录：保留 60 天；系统事件：保留 180 天；审计日志：保留 365 天；
- 不写逐轮心跳日志，只记录有意义的系统事件与审计操作，避免 SQLite 写放大。

## 升级、卸载与备份

### 升级

推荐使用管理菜单或子命令升级（会自动保留现有配置、访问方式、Nginx 站点与数据）：

```bash
sudo cdt-guard upgrade
# 或指定版本
sudo cdt-guard upgrade 1.2.3
```

也可以重新执行安装脚本：

```bash
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash
```

升级流程：

1. 校验新安装包 SHA-256；
2. 停止现有服务；
3. 将 `/var/lib/cdt-guard` 与 `/etc/cdt-guard` 打包备份到 `/var/backups/cdt-guard/pre-upgrade-<时间>.tar.gz`（`0600`）；
4. 保留现有配置文件、数据与访问方式，原子替换二进制并更新管理菜单/包装命令；
5. 启动服务并做健康检查；失败时自动回滚到旧二进制并输出最近日志。

### 卸载

支持三种方式（任选其一）：

```bash
# 1) 管理菜单
sudo cdt-guard
# 选择“10) 卸载面板”

# 2) 直接子命令
sudo cdt-guard uninstall            # 保留数据与配置
sudo cdt-guard uninstall --purge    # 彻底卸载

# 3) 无需本地安装脚本，直接通过在线脚本卸载
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --uninstall
curl -fsSL https://raw.githubusercontent.com/YCJE/CDTGuard/main/scripts/install.sh | sudo bash -s -- --uninstall --purge
```

卸载行为：

- 默认停止并移除服务、二进制、管理菜单、包装命令、Nginx 站点配置（仅移除本安装脚本管理的配置）与续期钩子，**保留** `/var/lib/cdt-guard`、`/etc/cdt-guard` 与证书；同时清理 `/etc/cdt-guard/domain` 标记，避免重装后显示过期的 HTTPS 地址。
- 加 `--purge` 会进一步删除 `/var/lib/cdt-guard`、`/etc/cdt-guard`、`/var/backups/cdt-guard`、ACME 验证目录、对应的 Let's Encrypt 证书（通过 `certbot delete`）以及 `cdt-guard` 系统用户/组。

## 本地开发与测试

环境要求：

- Go 1.24+
- Node.js 20+（推荐 22）/ npm

### 构建前端与后端

```bash
cd web
npm ci
npm run build
cd ..
go build -trimpath -ldflags "-s -w -X main.version=1.0.1" -o cdt-guard ./cmd/cdt-guard
./cdt-guard serve --data ./dev-data --listen 127.0.0.1:43210
```

前端构建产物输出到 `internal/web/dist` 并通过 `go:embed` 嵌入二进制；仓库已提交构建产物，因此单独执行 `go build` 也可用（修改前端后需重新 `npm run build`）。

### 前端开发模式

```bash
# 终端 A：启动后端
go run ./cmd/cdt-guard serve --data ./dev-data --listen 127.0.0.1:43210

# 终端 B：启动 Vite（/api 代理到 127.0.0.1:43210）
cd web
npm run dev
```

### 测试与检查

```bash
go test ./...
go vet ./...
cd web && npx tsc --noEmit && cd ..

# 200 实例 / 20 流量池读模型基准
go test ./internal/store -run '^$' -bench BenchmarkBuildOverview200Instances -benchmem -benchtime=30x
```

已包含的测试范围：

- `internal/security`：密码哈希、Token、AES-GCM 往返与篡改检测；
- `internal/scheduler`：Cron 解析预览与运行窗口；
- `internal/aliyun`：流量按区域池聚合与缓存、实例解析与 CDT 资格、账单分页聚合、CDT 账单筛选、启停停机模式；
- `internal/engine`：熔断只触发一次、锁存阻止手动/定时开机、数据过期阻止自动开机、人工停机与手动启动、次月自动恢复、熔断失败锁存、批量启停与设置、定时/保活成功路径、账单缓存、历史聚合；
- `internal/httpapi`：setup token、登录/CSRF、公开字段白名单与 ETag 304、公开历史、IP 权限、单机/多机约束、模式切换、多流量池添加/删除、密码重置吊销会话、可信代理；
- `internal/notify`：渠道启用判断、Webhook JSON 与 HMAC 签名、Telegram 请求格式。

基准参考：在开发机（i9-12900H）上，200 实例 / 20 流量池的 `BuildOverview + JSON 序列化` 约 3.7 ms/次。实际 VPS 性能取决于 CPU、SQLite 磁盘与反向代理。

## 发布流程

仓库包含两个 GitHub Actions 工作流：

- `CI`（`.github/workflows/ci.yml`）：前端构建、`go vet`、`go test -race ./...`、`shellcheck scripts/install.sh`。
- `Release`（`.github/workflows/release.yml`）：推送 `v*` 标签或手动触发，构建 `linux/amd64` 与 `linux/arm64` 静态二进制，打包并生成 `checksums.txt`，发布到 GitHub Release。

发布新版本示例：

```bash
git tag -a v1.0.1 -m "CDT Guard v1.0.1"
git push origin v1.0.1
```

安装包命名约定：`cdt-guard_<version>_linux_<arch>.tar.gz`；安装脚本根据 GitHub Release 的 `checksums.txt` 校验下载文件。

## API 概览

所有管理接口返回 JSON；错误结构为 `{"error":"code","message":"..."}`。认证使用 HttpOnly Session Cookie，写操作还需 `X-CSRF-Token`（与 `cg_csrf` Cookie 对应）。

### 无需登录

| 方法与路径 | 说明 |
| --- | --- |
| `GET /healthz`、`GET /readyz` | 存活/就绪检查 |
| `GET /api/v1/bootstrap` | 仅返回 `initialized`、`public_enabled`、`panel_mode` |
| `POST /api/v1/setup` | 使用一次性 token 完成首次初始化 |
| `POST /api/v1/auth/login`、`GET /api/v1/auth/session` | 登录/查询登录态 |
| `GET /api/public/v1/overview` | 公开只读概览（公开开关开启时；ETag/304） |
| `GET /api/public/v1/history?pool=<public_id>` | 公开趋势（同时开启公开趋势图时） |

### 需要管理员登录

| 方法与路径 | 说明 |
| --- | --- |
| `POST /api/v1/auth/logout` | 退出登录 |
| `PUT /api/v1/admin/password` | 修改管理员密码（吊销其他会话） |
| `GET /api/v1/overview` | 管理概览（流量池、实例、保护状态、摘要；不含 IP） |
| `GET /api/v1/instances/{id}` | 实例详情视图 |
| `GET /api/v1/instances/{id}/history?range=24h\|month` | 实例所在流量池历史 |
| `GET /api/v1/instances/{id}/network` | 按需查看公网 IPv4/IPv6（写审计） |
| `POST /api/v1/discovery` | 用临时 AK 发现指定地域实例（不保存凭据） |
| `POST /api/v1/accounts` | 添加云账号、流量池与选中实例 |
| `PATCH /api/v1/accounts/{id}`、`DELETE /api/v1/accounts/{id}` | 重命名/删除账号 |
| `POST /api/v1/accounts/{id}/discover` | 用已保存账号发现指定地域实例 |
| `POST /api/v1/accounts/{id}/pools` | 为现有账号添加另一个区域的流量池 |
| `PATCH /api/v1/pools/{id}`、`DELETE /api/v1/pools/{id}` | 更新/删除流量池 |
| `POST /api/v1/pools/{id}/refresh` | 刷新流量池（返回 Job） |
| `POST /api/v1/pools/{id}/guard/pause\|resume\|reset\|rearm` | 暂停/恢复保护、解除熔断、重新布防 |
| `POST /api/v1/pools/{id}/instances` | 向流量池添加同区域池实例 |
| `PATCH /api/v1/instances/{id}`、`DELETE /api/v1/instances/{id}` | 更新/移除实例配置（不影响云上实例） |
| `POST /api/v1/instances/{id}/actions/refresh\|start\|stop` | 单实例刷新/启停（返回 Job；冲突返回 409） |
| `POST /api/v1/batches` | 批量 `refresh` / `start` / `stop` / `update_settings` |
| `GET /api/v1/jobs/{id}` | 查询任务状态、结果或失败原因 |
| `GET /api/v1/billing`、`POST /api/v1/billing/refresh` | 查看/刷新费用账单 |
| `GET /api/v1/events`、`GET /api/v1/audit-logs` | 事件时间线与审计日志（`events` 支持 `limit` 及可选 `pool_id` / `instance_id` 过滤） |
| `GET /api/v1/settings`、`PUT /api/v1/settings` | 读取/更新常规、公开页、通知等设置 |
| `POST /api/v1/notifications/test/{channel}` | 发送测试通知（Job） |
| `POST /api/v1/schedules/preview` | Cron 未来 5 次执行时间预览 |
| `POST /api/v1/system/mode` | 切换单机/多机模式 |

常用错误码：`setup_token_invalid`、`invalid_credentials`、`rate_limited`、`login_locked`、`csrf_failed`、`invalid_region`、`guard_latched`、`data_stale_confirmation_required`、`instance_transitioning`、`instance_action_pending`、`already_running`、`single_mode_violation`、`mode_switch_conflict`、`cdt_not_eligible`、`confirm_required`、`batch_in_progress`、`still_over_threshold`、`last_pool`、`pool_exists`、`account_exists`。

## 项目结构

```text
cmd/cdt-guard/                二进制入口、配置加载、CLI（serve / migrate / admin reset-password / setup-token / healthcheck / version）
internal/domain/              领域模型、DTO、常量
internal/store/               SQLite WAL、迁移、设置加密、账号/池/实例仓储、历史聚合、任务队列、通知 Outbox、账单缓存、读模型
internal/aliyun/              阿里云 RPC 客户端（CDT / ECS / BSS）
internal/engine/              调度器、Worker、池级监控、熔断策略、实例动作、批量、定时/保活、账单、通知
internal/httpapi/             HTTP 路由、setup token、登录与 CSRF、可信代理、公开/管理 API
internal/notify/              SMTP / Telegram / Webhook 通知
internal/scheduler/           Cron 解析、下次执行、运行窗口
internal/security/            Argon2id、AES-GCM、Token
internal/web/                 go:embed 前端产物
web/                          React + TypeScript + Vite 前端源码
scripts/install.sh            一键安装/升级/卸载脚本
packaging/                    systemd 单元、Caddy/Nginx 示例
.github/workflows/            CI 与 Release 工作流
```

## 已知边界与路线图

当前 v1.0 的明确边界：

- 阿里云接口通过模拟响应、Fake Provider 与真实架构测试覆盖；首次接入真实账号时，请核对 RAM 权限、地域端点与 BSS 账单返回格式（尤其国际站与 CDT 2.0 产品命名）。
- BSS 当月账单本身存在延迟（CDT 账单最长 6 小时出账，月度正式账单可能更晚），页面金额仅供参考。
- 不提供 CDT 阶梯价/优惠券本地估算；费用以 BSS 实际账单为准。
- 不提供 Docker 镜像（请使用 systemd 二进制安装）。
- 未包含：云监控公网速率快通道、Passkey/TOTP、API Key / 桌面小组件、定时云备份/恢复、日报推送、多语言、多用户/RBAC、DDNS、多机轮换/负载均衡。
- Web UI 不提供 ECS 重启、重置密码、VNC、安全组或创建/释放实例等通用云控制台功能；仅管理开关机、状态、公网 IP 与流量保护。
- 自动关机不能防止因 API 延迟、权限错误、云侧故障导致的超额；如对成本封顶有硬性要求，请同时设置 ECS 带宽上限或云监控告警。

后续 P1 方向：云监控 `VPC_PublicIP_InternetOutRate` 快通道补盲、日报与账单明细、TOTP/Passkey、API Key 与小组件、加密备份/恢复、Docker 镜像、多语言。

## 免责声明

- CDT Guard 是第三方开源工具，与阿里云官方无关。
- 流量阈值、自动关机、保活与定时任务属于辅助运维能力，可能因云 API 延迟、限流、权限、网络或配置错误而失败或延迟。请勿将其作为唯一成本控制手段，并定期在阿里云控制台核对实例状态、流量与账单。
- 因使用本软件产生的费用、业务中断或数据损失，由使用者自行承担；请先在测试账号与非关键实例上验证后再用于生产。

## License

[MIT](LICENSE) © 2026 青柠（原始 CDT-Monitor）；CDT Guard 修改与重构部分保留相同 MIT 许可。
