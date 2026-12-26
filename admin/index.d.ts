import type { SpotArtName } from './app/utils/art'

declare module '#app' {
  interface PageMeta {
    // 访问页面所需的权限，见后端 perm.Catalogue；数组表示有其中任一项即可。
    permission?: string | string[]
    // 页面宽度（DESIGN.md 页面骨架）三档，都靠左：不写就铺满；narrow 是一栏读写和只有一两个数的清单（待处理、项目、员工等），最宽 800px；table 是表格页（日结、工资表、各张报表等），最宽 1056px，名字和数字不隔着半个屏幕。
    width?: 'narrow' | 'table'
    // 标题下一句灰字：这页管什么、怎么用。
    description?: string
    // 工作台（收银、预约、轮牌）：顶栏面包屑已经写了页名，正文不放插画和大标题，高度留给内容；标题只留给读屏。
    workbench?: boolean
    // 铺满的画面（今天）：不要页边距和标题，自己占满顶条和底栏之间的整块
    canvas?: boolean
    // 详情页（顾客档案）：页面自己画页头（头像、名字、一句话），外壳不放大标题；顶栏标题由页面写进 useState('page-crumb-title')。
    bare?: boolean
    // 标题上方的物件插画（DESIGN.md 插画）：名册、简报、核对类主页面放一张；有了它，页面里的空状态不再放插画（一屏最多一张）。
    art?: SpotArtName
  }
}

export {}
