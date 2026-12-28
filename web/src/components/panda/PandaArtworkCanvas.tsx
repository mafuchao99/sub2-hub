import { Pause, Play } from 'lucide-react'
import { useMemo, useState } from 'react'
import { cn } from '@/lib/utils'
import type { PandaThemeKey } from '@/types/monitor'

interface PandaArtworkCanvasProps {
  themeKey?: PandaThemeKey
  title: string
  subtitle: string
  edition?: string
  sanitizedSvg?: string
  compact?: boolean
  interactive?: boolean
  className?: string
}

const PALETTES: Record<
  PandaThemeKey,
  {
    outerBg: string
    cardBg: string
    skyTop: string
    skyBottom: string
    sunColor: string
    sunGlow: string
    hillFar: string
    hillNear: string
    bambooColor: string
    roadColor: string
    roadLine: string
    frameColor: string
    wheelColor: string
    scarfColor: string
    eyebrow: string
    textPrimary: string
    textSecondary: string
  }
> = {
  coastal: {
    outerBg: 'from-[#e5efe8] via-[#edf3ec] to-[#dbe9e0]',
    cardBg: '#f6f4ec',
    skyTop: '#edf3ec',
    skyBottom: '#f7f5ee',
    sunColor: '#e9c87b',
    sunGlow: '#f4e0a8',
    hillFar: '#cfe0d4',
    hillNear: '#bad2c3',
    bambooColor: '#6d9b7b',
    roadColor: '#e5e0cf',
    roadLine: '#c9c2ad',
    frameColor: '#d05737',
    wheelColor: '#243235',
    scarfColor: '#d9483b',
    eyebrow: 'BAMBOO CYCLING ARCHIVE',
    textPrimary: '#1f2f30',
    textSecondary: '#6f8180',
  },
  sunset: {
    outerBg: 'from-[#f4e5d8] via-[#f8ede2] to-[#ecd6c4]',
    cardBg: '#fbf6ef',
    skyTop: '#f9e7d6',
    skyBottom: '#fcf5ec',
    sunColor: '#ee9b6c',
    sunGlow: '#f7c5a1',
    hillFar: '#e4c7b5',
    hillNear: '#d7b09d',
    bambooColor: '#7a9975',
    roadColor: '#eadbc9',
    roadLine: '#cfbda8',
    frameColor: '#2d7b7e',
    wheelColor: '#2f2d34',
    scarfColor: '#e8a838',
    eyebrow: 'GOLDEN HOUR ARCHIVE',
    textPrimary: '#3a2d2b',
    textSecondary: '#8a746c',
  },
  studio: {
    outerBg: 'from-[#e4edf6] via-[#eef3f9] to-[#d8e5f2]',
    cardBg: '#f7f9fc',
    skyTop: '#e7f0fa',
    skyBottom: '#f8fafd',
    sunColor: '#f1d483',
    sunGlow: '#f8e6b4',
    hillFar: '#c8d9eb',
    hillNear: '#b3c9e1',
    bambooColor: '#5c8a7a',
    roadColor: '#e2e8f0',
    roadLine: '#bcc9d8',
    frameColor: '#3b5bdb',
    wheelColor: '#232e3f',
    scarfColor: '#e8590c',
    eyebrow: 'MORNING BREEZE EDITION',
    textPrimary: '#1f2d3d',
    textSecondary: '#6b7e94',
  },
}

/**
 * Renders either a real backend-generated sanitized SVG (inside a zero-privilege sandboxed iframe
 * for defense-in-depth XSS isolation) OR a high-craft fallback Panda SVG illustration for demo preview.
 */
export function PandaArtworkCanvas({
  themeKey = 'coastal',
  title,
  subtitle,
  edition = 'PANDA STUDIES / NO. 01',
  sanitizedSvg,
  compact = false,
  interactive = true,
  className,
}: PandaArtworkCanvasProps) {
  const [playing, setPlaying] = useState(true)
  const p = PALETTES[themeKey]

  const sandboxDoc = useMemo(() => {
    if (!sanitizedSvg) return ''
    return `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src 'none';"><style>
      html,body{margin:0;padding:0;width:100%;height:100%;overflow:hidden;display:flex;align-items:center;justify-content:center;background:#f6f4ec;}
      svg{width:100%;height:100%;display:block;}
    </style></head><body>${sanitizedSvg}</body></html>`
  }, [sanitizedSvg])

  if (sanitizedSvg) {
    return (
      <div
        className={cn(
          'relative overflow-hidden bg-gradient-to-br select-none',
          p.outerBg,
          compact
            ? 'aspect-[16/10] rounded-lg p-1'
            : 'aspect-[16/10.2] rounded-2xl p-3 sm:p-6',
          className
        )}
      >
        <div
          className={cn(
            'relative h-full w-full overflow-hidden border border-black/[0.06] bg-[#f6f4ec] shadow-sm',
            compact ? 'rounded-md' : 'rounded-2xl'
          )}
        >
          {/* sandbox="" blocks ALL scripts, forms, popups, and parent DOM access */}
          <iframe
            title={`SVG 创作作品：${title}`}
            sandbox=''
            srcDoc={sandboxDoc}
            className='pointer-events-none h-full w-full border-0'
          />
        </div>
      </div>
    )
  }

  const spinStyle = playing
    ? { animation: 'pandaWheelSpin 4.2s linear infinite' }
    : undefined
  const bobStyle = playing
    ? { animation: 'pandaBob 2.1s ease-in-out infinite' }
    : undefined

  return (
    <div
      className={cn(
        'relative overflow-hidden bg-gradient-to-br select-none',
        p.outerBg,
        compact
          ? 'aspect-[16/10] rounded-lg p-1.5'
          : 'aspect-[16/10.2] rounded-2xl p-4 sm:p-8',
        className
      )}
    >
      <style>{`
        @keyframes pandaWheelSpin {
          from { transform: rotate(0deg); }
          to { transform: rotate(360deg); }
        }
        @keyframes pandaBob {
          0%, 100% { transform: translateY(0px); }
          50% { transform: translateY(-2.5px); }
        }
      `}</style>

      <div
        className={cn(
          'relative h-full w-full overflow-hidden border border-black/[0.05] shadow-[0_14px_38px_-18px_rgba(15,23,42,0.18)]',
          compact ? 'rounded-md' : 'rounded-2xl'
        )}
        style={{ backgroundColor: p.cardBg }}
      >
        <svg
          viewBox='0 0 800 500'
          className='h-full w-full'
          xmlns='http://www.w3.org/2000/svg'
          role='img'
          aria-label={`熊猫骑自行车 SVG 作品：${title}`}
        >
          <defs>
            <linearGradient id={`pSky-${themeKey}`} x1='0' y1='0' x2='0' y2='1'>
              <stop offset='0%' stopColor={p.skyTop} />
              <stop offset='100%' stopColor={p.skyBottom} />
            </linearGradient>
            <radialGradient id={`pSun-${themeKey}`} cx='50%' cy='50%' r='50%'>
              <stop offset='0%' stopColor={p.sunGlow} stopOpacity='0.75' />
              <stop offset='100%' stopColor={p.sunGlow} stopOpacity='0' />
            </radialGradient>
          </defs>

          <rect x='0' y='0' width='800' height='500' fill={`url(#pSky-${themeKey})`} />
          <circle cx='655' cy='112' r='82' fill={`url(#pSun-${themeKey})`} />
          <circle cx='655' cy='112' r='42' fill={p.sunColor} opacity='0.88' />

          {/* 远山与竹影 */}
          <path
            d='M 0 326 Q 145 270 295 308 T 615 294 T 800 315 L 800 380 L 0 380 Z'
            fill={p.hillFar}
          />
          <path
            d='M 0 344 Q 210 306 420 332 T 800 326 L 800 382 L 0 382 Z'
            fill={p.hillNear}
            opacity='0.85'
          />

          {/* 右侧几竿清竹 */}
          <g stroke={p.bambooColor} strokeWidth='4' strokeLinecap='round' opacity='0.55'>
            <line x1='730' y1='380' x2='736' y2='210' />
            <line x1='752' y1='380' x2='760' y2='240' />
            <path d='M 733 260 Q 714 252 706 262' fill='none' strokeWidth='2.5' />
            <path d='M 735 235 Q 752 224 766 232' fill='none' strokeWidth='2.5' />
            <path d='M 756 280 Q 774 270 784 278' fill='none' strokeWidth='2.5' />
          </g>

          {/* 单车道 */}
          <rect x='0' y='380' width='800' height='120' fill={p.roadColor} />
          <line x1='0' y1='380' x2='800' y2='380' stroke={p.roadLine} strokeWidth='2' />
          <line
            x1='40'
            y1='424'
            x2='760'
            y2='424'
            stroke={p.roadLine}
            strokeWidth='2'
            strokeDasharray='18 22'
            opacity='0.75'
          />
          <ellipse cx='425' cy='406' rx='136' ry='11' fill='#1e293b' opacity='0.09' />

          {/* 主角：大熊猫骑复古自行车 + 随机红围巾 & 车筐竹笋 */}
          <g transform='translate(285, 165)'>
            {/* 后轮 */}
            <g transform='translate(72, 182)'>
              <g style={spinStyle}>
                <circle r='50' fill='none' stroke={p.wheelColor} strokeWidth='6' />
                <circle r='42' fill='none' stroke={p.wheelColor} strokeWidth='1.4' opacity='0.35' />
                {[0, 30, 60, 90, 120, 150].map((deg) => (
                  <line
                    key={deg}
                    x1='-45'
                    y1='0'
                    x2='45'
                    y2='0'
                    stroke={p.wheelColor}
                    strokeWidth='1.3'
                    opacity='0.45'
                    transform={`rotate(${deg})`}
                  />
                ))}
                <circle r='6' fill={p.frameColor} />
              </g>
            </g>

            {/* 前轮 */}
            <g transform='translate(238, 182)'>
              <g style={spinStyle}>
                <circle r='50' fill='none' stroke={p.wheelColor} strokeWidth='6' />
                <circle r='42' fill='none' stroke={p.wheelColor} strokeWidth='1.4' opacity='0.35' />
                {[0, 30, 60, 90, 120, 150].map((deg) => (
                  <line
                    key={deg}
                    x1='-45'
                    y1='0'
                    x2='45'
                    y2='0'
                    stroke={p.wheelColor}
                    strokeWidth='1.3'
                    opacity='0.45'
                    transform={`rotate(${deg})`}
                  />
                ))}
                <circle r='6' fill={p.frameColor} />
              </g>
            </g>

            <g style={bobStyle}>
              {/* 车架 */}
              <path
                d='M 72 182 L 146 182 L 204 114 L 116 114 Z'
                fill='none'
                stroke={p.frameColor}
                strokeWidth='6.5'
                strokeLinejoin='round'
                strokeLinecap='round'
              />
              <line x1='146' y1='182' x2='111' y2='98' stroke={p.frameColor} strokeWidth='6.5' strokeLinecap='round' />
              <line x1='238' y1='182' x2='196' y2='86' stroke={p.frameColor} strokeWidth='6.5' strokeLinecap='round' />
              <path d='M 92 96 Q 112 91 129 98 Q 115 105 94 103 Z' fill='#334155' />
              <path d='M 196 86 Q 192 75 208 75 L 222 75' fill='none' stroke='#334155' strokeWidth='5.5' strokeLinecap='round' />

              {/* 车筐 + 两根翠绿竹笋（随机防作弊细节） */}
              <path d='M 218 88 L 254 88 L 248 118 L 222 118 Z' fill='#d7b78a' stroke='#8a673c' strokeWidth='2.2' />
              <path d='M 228 88 L 233 62 L 239 88 Z' fill='#4d9a5b' stroke='#2c5f37' strokeWidth='1.6' />
              <path d='M 239 88 L 246 66 L 249 88 Z' fill='#66b26f' stroke='#2c5f37' strokeWidth='1.6' />

              {/* 牙盘与踏板 */}
              <circle cx='146' cy='182' r='13' fill='#ffffff' stroke='#334155' strokeWidth='3.5' />
              <line x1='146' y1='182' x2='158' y2='198' stroke='#334155' strokeWidth='3.5' strokeLinecap='round' />

              {/* 熊猫后腿 */}
              <path d='M 118 96 L 146 146 L 154 192' fill='none' stroke='#1f2937' strokeWidth='15' strokeLinecap='round' strokeLinejoin='round' />
              {/* 熊猫圆滚滚白色身躯 */}
              <ellipse cx='120' cy='76' rx='42' ry='36' fill='#ffffff' stroke='#1f2937' strokeWidth='3' />
              {/* 黑色小圆尾巴 */}
              <circle cx='78' cy='86' r='8' fill='#1f2937' />
              {/* 黑色肩带/前臂抓车把 */}
              <path d='M 136 60 Q 168 62 204 75' fill='none' stroke='#1f2937' strokeWidth='15' strokeLinecap='round' />
              {/* 飘动围巾（随机配色配饰） */}
              <path d='M 142 46 Q 100 38 72 49 Q 96 60 140 57 Z' fill={p.scarfColor} />
              {/* 熊猫前腿 */}
              <path d='M 112 96 L 136 144 L 144 176' fill='none' stroke='#1f2937' strokeWidth='16' strokeLinecap='round' strokeLinejoin='round' />

              {/* 熊猫头部与标志性黑白耳眼 */}
              <circle cx='146' cy='10' r='11' fill='#1f2937' />
              <circle cx='186' cy='12' r='11' fill='#1f2937' />
              <circle cx='166' cy='30' r='28' fill='#ffffff' stroke='#1f2937' strokeWidth='3' />
              {/* 黑眼圈与亮眼睛 */}
              <ellipse cx='158' cy='28' rx='7' ry='9' transform='rotate(-14 158 28)' fill='#1f2937' />
              <ellipse cx='178' cy='28' rx='7' ry='9' transform='rotate(14 178 28)' fill='#1f2937' />
              <circle cx='159' cy='26' r='2.3' fill='#ffffff' />
              <circle cx='177' cy='26' r='2.3' fill='#ffffff' />
              {/* 鼻头与微笑 */}
              <ellipse cx='169' cy='37' rx='4.5' ry='3' fill='#1f2937' />
              <path d='M 164 42 Q 169 47 174 42' fill='none' stroke='#1f2937' strokeWidth='2.2' strokeLinecap='round' />
            </g>
          </g>

          {!compact && (
            <g>
              <text x='54' y='72' fontSize='11' fontWeight='600' letterSpacing='2.4' fill={p.textSecondary}>
                {p.eyebrow}
              </text>
              <text x='52' y='118' fontSize='34' fontWeight='600' fill={p.textPrimary}>
                {title}
              </text>
              <text x='54' y='148' fontSize='14' fill={p.textSecondary}>
                {subtitle}
              </text>
              <text x='54' y='468' fontSize='11' fill={p.textSecondary} opacity='0.85'>
                • 动态防作弊随机场景 · 独立视觉裁判验收
              </text>
              <text x='400' y='468' textAnchor='middle' fontSize='11' letterSpacing='2' fill={p.textSecondary} opacity='0.8'>
                {edition}
              </text>
            </g>
          )}
        </svg>

        {!compact && interactive && (
          <button
            type='button'
            onClick={(e) => {
              e.stopPropagation()
              setPlaying((v) => !v)
            }}
            className='absolute right-4 bottom-4 inline-flex items-center gap-1.5 rounded-full border border-black/10 bg-white/75 px-3 py-1 text-[11px] font-medium text-slate-700 backdrop-blur-sm transition hover:bg-white'
          >
            {playing ? (
              <>
                <Pause className='h-3 w-3' />
                暂停
              </>
            ) : (
              <>
                <Play className='h-3 w-3' />
                播放
              </>
            )}
          </button>
        )}
      </div>
    </div>
  )
}
