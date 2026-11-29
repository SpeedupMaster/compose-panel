import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { post } from '../api'
import { CodeArea, EnvEditor, EnvVar, SiteSuggestion, validateCompose, Validation, ValidationResult } from '../components/editors'
import { Card, ErrorBox, Field, Page, Select, useJobLog, useToast } from '../components/ui'

export default function ProjectNew() {
  const nav = useNavigate()
  const toast = useToast()
  const openJob = useJobLog()
  const [source, setSource] = useState<'inline' | 'git'>('inline')
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [compose, setCompose] = useState('services:\n  web:\n    image: \n    restart: unless-stopped\n')
  const [env, setEnv] = useState<EnvVar[]>([])
  const [gitUrl, setGitUrl] = useState('')
  const [gitBranch, setGitBranch] = useState('main')
  const [gitComposePath, setGitComposePath] = useState('compose.yml')
  const [autoDeploy, setAutoDeploy] = useState(true)
  const [domain, setDomain] = useState('')
  const [service, setService] = useState('')
  const [port, setPort] = useState('')
  // Fields the user typed into themselves; compose detection never overwrites those.
  const touched = useRef({ domain: false, service: false, port: false })
  const [deploy, setDeploy] = useState(true)
  const [v, setV] = useState<Validation | null>(null)
  const [busy, setBusy] = useState(false)
  const [err, setErr] = useState<unknown>()

  // Fill domain / service / port from what the compose file says, leaving fields the user set alone.
  const applySuggestion = (sg: SiteSuggestion | null | undefined, services: string[]) => {
    const t = touched.current
    const svc = t.service && services.includes(service) ? service : sg?.service || services[0] || ''
    if (!t.service) setService(svc)
    if (!t.port) {
      const p = svc === sg?.service ? sg.port : sg?.ports?.[svc]?.[0] || 0
      setPort(p ? String(p) : '')
    }
    if (!t.domain && sg?.domains?.length) setDomain(sg.domains.join(', '))
  }

  const validate = async (quiet = false) => {
    try {
      const r = await validateCompose(compose, env, name)
      setV(r)
      if (r.valid) applySuggestion(r.site, r.services || [])
      return r
    } catch (e) {
      if (!quiet) toast.err(e)
    }
  }

  // Re-check the compose file shortly after the user stops editing it.
  useEffect(() => {
    if (source !== 'inline' || !compose.trim()) return
    const t = setTimeout(() => validate(true), 900)
    return () => clearTimeout(t)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [compose, env, source])

  const submit = async () => {
    setErr(undefined)
    if (source === 'inline') {
      const r = await validate()
      if (!r?.valid) return
    }
    setBusy(true)
    try {
      const res = await post('/projects', { name, description, source, compose: source === 'inline' ? compose : '', env, gitUrl, gitBranch, gitComposePath, autoDeploy, deploy, options: {} })
      if (domain.trim()) {
        const svc = service || v?.services?.[0] || ''
        try {
          const r = await post('/sites', { domains: domain.split(/[\s,]+/).filter(Boolean), kind: 'proxy', projectId: res.id, service: svc, port: Number(port) || 80, hsts: true, compress: true, enabled: true })
          if (r.warning) toast.err(r.warning)
        } catch (e) {
          toast.err('项目已创建，但站点创建失败：' + (e as Error).message)
        }
      }
      toast.ok('项目已创建')
      if (res.jobId) openJob(res.jobId, `部署 ${name}`)
      nav(`/projects/${res.id}`)
    } catch (e) {
      setErr(e)
    } finally {
      setBusy(false)
    }
  }

  const site = v?.valid ? v.site : null
  const autoPort = site && !touched.current.port && port !== '' && site.ports?.[service]?.[0] === Number(port)
  const portHint = autoPort
    ? ({ label: '已从代理标签/环境变量识别', compose: '已从 compose 的 expose/ports 识别', image: '已从镜像 EXPOSE 识别', known: '按该镜像的常用端口推测，请确认' } as Record<string, string>)[site.portsFrom?.[service] || ''] || undefined
    : undefined

  return (
    <Page title="新建项目" crumbs={<><Link to="/projects">项目</Link> / 新建</>}>
      <Card title="基本信息">
        <div className="form-grid">
          <Field label="项目名" hint="小写字母、数字、- 和 _；也是 Compose 项目名">
            <input className="input mono" value={name} onChange={(e) => setName(e.target.value.toLowerCase())} placeholder="my-app" autoFocus />
          </Field>
          <Field label="描述（可选）">
            <input className="input" value={description} onChange={(e) => setDescription(e.target.value)} />
          </Field>
        </div>
        <div className="row" style={{ marginTop: 16 }}>
          <span className="label">来源</span>
          <div className="seg" role="group" aria-label="来源">
            <button className={source === 'inline' ? 'on' : ''} onClick={() => setSource('inline')}>在面板中编写</button>
            <button className={source === 'git' ? 'on' : ''} onClick={() => setSource('git')}>Git 仓库</button>
          </div>
        </div>
      </Card>

      {source === 'inline' ? (
        <>
          <Card title="compose.yml" actions={<button className="btn btn-sm" onClick={() => validate()}>校验</button>}>
            <div className="col" style={{ gap: 12 }}>
              <CodeArea label="compose.yml" value={compose} onChange={(x) => { setCompose(x); setV(null) }} />
              <ValidationResult v={v} />
              <p className="label" style={{ margin: 0 }}>面板会自动把服务接入代理网络并生成覆盖文件，无需在这里写 networks 或端口映射。</p>
            </div>
          </Card>
        </>
      ) : (
        <Card title="Git 仓库">
          <div className="form-grid">
            <Field label="仓库地址" hint="HTTPS 或 SSH（git@…）。SSH 仓库创建后会生成部署公钥。">
              <input className="input mono" value={gitUrl} onChange={(e) => setGitUrl(e.target.value)} placeholder="git@github.com:me/app.git" />
            </Field>
            <Field label="分支">
              <input className="input mono" value={gitBranch} onChange={(e) => setGitBranch(e.target.value)} />
            </Field>
            <Field label="Compose 文件路径">
              <input className="input mono" value={gitComposePath} onChange={(e) => setGitComposePath(e.target.value)} />
            </Field>
          </div>
          <label className="check" style={{ marginTop: 12 }}>
            <input type="checkbox" checked={autoDeploy} onChange={(e) => setAutoDeploy(e.target.checked)} />收到 Webhook 推送时自动部署
          </label>
          {(gitUrl.startsWith('git@') || gitUrl.startsWith('ssh://')) && (
            <div className="alert warn" style={{ marginTop: 12 }}>SSH 仓库需要先把部署公钥添加到仓库，再进行首次部署。建议先不勾选「创建后立即部署」。</div>
          )}
        </Card>
      )}

      <Card title="环境变量">
        <EnvEditor env={env} onChange={setEnv} />
      </Card>

      <Card title="域名（可选）">
        <div className="form-grid">
          <Field label="域名" hint={site?.domains?.length && domain === site.domains.join(', ') ? '已从 compose 的代理配置中识别；多个用逗号分隔，会自动申请 HTTPS 证书' : '多个用逗号分隔；会自动申请 HTTPS 证书'}>
            <input className="input mono" value={domain} onChange={(e) => { touched.current.domain = true; setDomain(e.target.value) }} placeholder="app.example.com" />
          </Field>
          <Field label="服务" hint={site && service === site.service && !touched.current.service ? '已自动选择对外提供 Web 的服务' : undefined}>
            {v?.services?.length ? (
              <Select value={service} onChange={(x) => {
                touched.current.service = true
                setService(x)
                const p = site?.ports?.[x]?.[0]
                if (!touched.current.port) setPort(p ? String(p) : '')
              }}>
                {v.services.map((s) => <option key={s}>{s}</option>)}
              </Select>
            ) : (
              <input className="input mono" value={service} onChange={(e) => { touched.current.service = true; setService(e.target.value) }} placeholder="web" />
            )}
          </Field>
          <Field label="容器端口" hint={portHint}>
            <input className="input mono" value={port} onChange={(e) => { touched.current.port = true; setPort(e.target.value) }} placeholder={site && !site.ports?.[service]?.length ? '未识别，请填写' : '80'} inputMode="numeric" />
            {(site?.ports?.[service]?.length || 0) > 1 && (
              <div className="row wrap" style={{ gap: 6 }}>
                {site!.ports[service].map((p) => (
                  <button key={p} type="button" className={'chip' + (String(p) === port ? ' on' : '')} onClick={() => { touched.current.port = true; setPort(String(p)) }}>{p}</button>
                ))}
              </div>
            )}
          </Field>
        </div>
      </Card>

      <ErrorBox error={err} />
      <div className="row wrap">
        <label className="check"><input type="checkbox" checked={deploy} onChange={(e) => setDeploy(e.target.checked)} />创建后立即部署</label>
        <span className="spacer" />
        <Link className="btn" to="/projects">取消</Link>
        <button className="btn btn-primary" disabled={busy || !name} onClick={submit}>{busy ? '创建中…' : '创建项目'}</button>
      </div>
    </Page>
  )
}

