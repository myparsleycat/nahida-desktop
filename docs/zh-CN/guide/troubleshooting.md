# 故障排查

## 添加游戏时无法选择导入器

在 [XXMI](../others/set-up-xxmi) 中检查所选启动器。使用内置启动器时，请指定游戏文件夹并安装对应的导入器包。返回[游戏设置](../features/mod-manager/games)，选择已安装的导入器。

## 同时启用两个模组时发生冲突

启用要保留的模组，运行[查找冲突](../features/mod-manager/mod-tools#find-conflict)。每次工具分批禁用其他模组后，在游戏中检查问题是否仍然出现。如果问题出现在游戏更新后，也请查看[游戏专用修复工具](../features/mod-manager/mod-tools#fix)。

## 模型缺少纹理或动作

检查[角色设置](../features/mod-manager/character-data)。播放角色动作需要对应的动作数据，且网格必须有骨骼权重。如果部分区域显示游戏原始纹理，请检查[纹理选择](../features/mod-manager/model-viewer#texture-choice)。

## 只能看到游戏内通知，无法打开面板

在[游戏内覆盖层](../features/game-overlay)设置中开启模组管理器。切换到游戏窗口并按快捷键，默认为 `Ctrl+Shift+F12`。

## 上传时传输量没有增加

请检查[传输状态](../features/transfers)。显示“正在检查已有文件”时，服务器正在核对可复用的文件，进度可能会暂时停在 0%。核对完成后会开始上传其余文件。

## 反馈问题

在[设置中的问题反馈](../features/settings#report-a-problem)里写明游戏名称、复现步骤、预期结果和实际结果。必要时附上截图或日志。
