// 没有照片时用姓氏占位：复姓取两个字，外文名取首字母，其余取第一个字。
const COMPOUND = ['欧阳', '司徒', '诸葛', '上官', '司马', '东方', '独孤', '南宫', '夏侯', '皇甫', '尉迟', '公孙', '慕容', '令狐', '长孙', '宇文', '端木', '百里', '呼延', '轩辕']

export function surname(name: string) {
  const text = name.trim()
  const two = text.slice(0, 2)
  if (text.length > 2 && COMPOUND.includes(two)) return two
  return [...text][0]?.toUpperCase() ?? ''
}
